# C4 model change log

Every architecture change lands here in the same PR that changes the code and the
diagrams: what changed, why, and which diagrams were updated. Newest first. Format
and rules: [README.md](README.md#maintenance-rule).

## 2026-12-24: a platform run raises the memory limit of two Cluster API providers

**What changed**
- In component "Platform runs", `internal/platformlife/capmox.go` (`providerRoom`) sets the memory limit of the Deployments
  `capmox-system/capmox-controller-manager` (seed and platform cluster) and `kamaji-system/capi-kamaji-controller-manager`
  (platform cluster) to 512Mi in stages 7 and 9, when it is lower. The installer does it in stage 50.

**Why**
- #1094: both providers keep every Secret of their cluster in memory, and upstream's manifests limit them to 128Mi. The
  limits are in the manifests of the clusterctl image, which are applied once, so neither a chart nor a BOM value reaches an
  installed platform.

**Diagrams updated:** none; `c2-containers.md` (text on `capmox.yml`).

## 2026-12-24: the customer realm gets the portal's mail server

**What changed**
- In the Keycloak ProxCloud installs (Compose, the installer, chart with `keycloakx.enabled` and
  `auth.sso.enabled`), the API writes `smtpServer` and
  `resetPasswordAllowed` of the customer realm from the portal's mail settings (`internal/platform/sso/realmmail.go`;
  start, 5-minute reconcile, integration saved or deleted). The switch is `PROXCLOUD_SSO_KC_MANAGE_MAIL`.
- Trust boundary: the service account `proxcloud-idp-admin` gets `manage-realm` in that realm. The realm job adds it only
  where ProxCloud runs Keycloak; `files/keycloak-sso.json`, which an operator applies to a Keycloak of their own, does not.
- New collection `sso_realm_mail`: the mail server ProxCloud wrote last, the password encrypted with the API's key.
- The realm job no longer sets `resetPasswordAllowed` for the bundled Keycloak, also with `auth.sso.enabled` off, where
  nothing is synced and the realm keeps the value it has.
- New flow `proxcloud reset password` in the customer realm, in force where the API sets the mail server: the mail, the
  account's one-time code when it has one, then the new password.

**Why**
- #1207: "Forgot password?" was offered and no mail was sent. Keycloak has no narrower role for the mail server. The
  account could already set every customer's password, so the reach in the customer realm grows little; the operators'
  realm (`master`) is left out, because `manage-realm` there reaches all of Keycloak. The earlier objection to a realm mail
  server, the mail link of Keycloak's stock first-login flow, no longer holds: organizations' providers are on
  `proxcloud first login`, and no first server is set while one is not.
- Keycloak's own reset flow sets up a new one-time code without asking for the old one. Turned on by an upgrade, it would
  have made the mailbox enough to get past the second factor.

**Diagrams updated:** c1-context.md (Keycloak to SMTP relay), c2-containers.md (Keycloak row), c3-components.md (Per-org SSO row)

## 2026-12-24: A project whose VMs cannot be proved waits alone in the metering pass

**What changed**
- The Proxmox state sampler (`internal/cloud/syncjob/pve_meter.go`, `meterSampled`) keeps the projects a pass could not
  prove in `meterState.unproved` (name, last good sample, last try, cause) and moves the provider's heartbeat when it
  proved at least one. A pass that proves none is a failed sample of the provider, as before.
- The staleness policy judges each resource by its project (`cloud.MeterState.ProjectStale`): the provider's heartbeat
  or the project's own last good sample older than 30 minutes writes the interval off. Alert, audit events and the
  30 minutes are the same, once for each project (`alertWaits`).
- A project's VM proof (`internal/cloud/pve/vm_inventory.go`) compares its own pool between two reads of the page, not
  every VM of the cluster, and the sampler's proof accepts the locks `backup`, `snapshot` and `snapshot-delete`. The
  full sync and the address release accept no lock and the release still compares every VM. A row retired because another
  pool's VM holds its number compares that VM too, and reads its config again.
- The sampler archives the disks of a VM it proved gone or replaced (`retireGoneDisks`, `GoneDisks`).
- `meterState.unobserved` keeps the stale times that are over. They go to the rating engine as `unobserved` on the billing
  resource (`pkg/billingapi`): a charge leaves out each unit after the watermark that ended in one.
- The sampler keeps the heartbeat of a disabled provider (`meterDisabled`): it is billed at its last known state, so its
  time is neither announced nor kept as written off when it is enabled again.
- A charge asks for the state at its own time (`ProjectStale` reads `unobserved` too), so one that runs late answers as one
  on time. A project that is not rated is judged at its stop (`billingjob.billingResources`), as its deletion judged it.
- A good sample announces a provider outage no failed sample had announced yet (`alertStale`).
- `GET /admin/service/{id}` answers `meteringWaits`, shown on the provider's page.

**Why**
- One locked VM or one offline node failed the whole provider's sample, and after 30 minutes stopped the billing of
  every customer on it. The proof is one project's, so its failure is too.

**Diagrams updated:** `c3-components.md` (rows Proxmox state sampler and Staleness policy).

**Files:** `internal/cloud/meter.go`, `internal/cloud/syncjob/{pve_meter,job}.go`,
`internal/cloud/pve/{vm_inventory,vm_inventory_data,vm_inventory_ip,syncprovider}.go`,
`pkg/billingapi/resource.go`, `internal/platform/pricing/{resource,apiadapter,bill_build}.go`,
`internal/platform/billingjob/billingjob.go`, `internal/platform/admin/{handler,pveadmin}.go`,
`web/admin/src/pages/system/CloudProviderDetailPage.tsx`,
`web/admin/src/pages/system/CloudProvidersPage.tsx`, `docs/billing.md`, `docs/vm-inventory-safety.md`,
`docs/api.md`, `docs/data-model.md`.

## 2026-12-23: one place picks a customer's tax rates, and a bill keeps them

**What changed**
- Billing component, behaviour change, no new element: `billing.TaxTable` picks the tax rates for every bill, document,
  mail, charge, deposit, order and payment. It applies the billing profile's `taxConfiguration`.
- The send stores the rates on the bill (`bill.taxRates`); an issued bill no longer reads the current ones.

**Why**
- Twelve callers selected rates by country alone, so the Tax tab did nothing (#891). An amount that follows a setting
  has to stay on a bill that was issued before the setting changed.

**Diagrams updated:** c4-code.md (rating table)

## 2026-12-23: an upgrade reads the memory of the platform's control plane

**What changed**
- In component "Platform installations" the plan has the row `controlPlane.memory` (`internal/platformlife/cpmemory.go`). It
  reads the Machines and ProxmoxMachines of the platform cluster on the seed and takes the smaller of what runs and what the settings
  say. The start of a run asks the same function about the move it would make, with the settings it holds locked (`startApply`), before the record
  names the target.
- In component "Platform runs" an upgrade also compares each node group's MachineDeployments and their machine templates on the seed with
  the settings (`unapplied`), where it looks for machines that it would take away: in the plan, stage 1, 7 and 9. In mode `bom` the import
  receipts of Template updates and the template pool on Proxmox say which node template the run would use.
- The Check has the warning `control-plane-memory`. The presets and the installer give the control plane 6 GiB.

**Why:** the API server needs about half a GiB more while Cilium moves, and a machine of 4 GiB did not come back from that. Once an upgrade
has started no apply gives a machine another size, so the refusal comes before the start and not in stage 1.

**Diagrams updated:** none (no container or relation of the diagrams changed)

## 2026-12-23: charts whose planned stops are shorter (no new element)

**What changed**
- `proxmox-kamaji-cluster` 0.2.0: every hosted API server runs with `--shutdown-delay-duration=10s`, in one
  `apiServer.extraArgs` list with the sign-in arguments, because the control plane provider replaces the list on the
  TenantControlPlane and Kamaji adds it to its own flags. Several replicas get a soft spread over the machines and a
  PodDisruptionBudget (`maxUnavailable: 1`) on the pods Kamaji labels with the control plane's name.
- `database-cluster` 0.6.2: `primaryUpdateMethod: switchover` for several CloudNativePG instances,
  `scheduling.antiAffinity`, and a global grant for MariaDB's `app` without `READ ONLY ADMIN`. With several MariaDB
  instances the proxies are synced after that grant, and a last sync wave (an empty ConfigMap) makes ArgoCD wait for them:
  the portal reads from the successful sync that no connection keeps the old right.
- `proxcloud-services-gateway` 0.3.3: a `preStop` sleep of 5 s and a grace period of 300 s for the HAProxy pods.
- `proxcloud-sandbox` 0.2.7: a newer `sandbox-proxy` image. The publish job of that chart refuses an image without a digest.
- The platform BOM pins the four versions by digest.

**Why:** a platform upgrade replaces these pods, and each replacement refused requests, cut transfers or, on a replicated
MariaDB, lost writes that a client had been told were stored (#1179).

**Diagrams updated:** none; no container, call or credential changed.

## 2026-12-23: placement and holds of database actions, high availability for existing clusters

**What changed**
- Component "DBaaS": `placement.go` decides where the instances of a database go (`config.database.scheduling`:
  `zoneKey`, `antiAffinity`, `machines`), at create and in `SCALE_REPLICAS` (`Service.SetInstances`). `holds.go` decides
  which actions a database does not take now (`PatchDatabaseAction`), from the Application the change is written over and
  from what ArgoCD last applied (`status.history`), not from the pinned chart or the health of the database. The autoscale tick follows the MariaDB rule
  in its own write. In component "Platform runs" stage 10 writes that block from the `dbaas` group (`ProviderBodies`), and
  the offer of one instance and three on every site. `SetInstances` pins a PostgreSQL or FerretDB database on a chart before 0.6.2 to
  the provider's chart when it adds instances, except on a store the operator configured. The sync writes `replicas_ready` in the row.
- Component "Managed Kubernetes": the cluster action `SET_HA` (`cloud_kamaji_ha.go`, `kamaji.SetHA`). It reads
  `status.etcd` of the managed-services installation that registered the provider
  (`externalservice.Service.SharedEtcd`), a new read of the collection `platformInstallation` outside component
  "Platform runs". Only a run writes it.
- The cluster's row carries `cp_replicas_live`, the replicas that exist, at most those on the TenantControlPlane's spec, beside `cp_replicas`, the ones asked for. Billing
  reads the first.
- The price preview (`clientpricing.go`) answers an error when a read of the store or the rating fails (in a list, on the entry of the resource a rule cannot rate), instead of an empty
  or partial price.
- The project's service list carries `kubernetesHA`, `databasePlacementNote` and `databaseMaxNewReplicas`. New MCP tool `enable_kubernetes_ha`.
- No new right on any cluster, no new environment variable, no migration.

**Why**
- A database that gets several instances after a platform upgrade was not touched by that run, and its old chart names no
  switchover. The portal may only read `Cluster` objects, so the chart brings it.
- The placement of a site can change after a database was made, and an older chart ignores the soft rule: the portal must
  look at the chart the database has after the change.
- CloudNativePG refuses an image and parameters in one change when it switches over, and ArgoCD would try that change for
  ever.
- A pinned chart can wait for minutes, or for ever if its sync fails: neither a MariaDB restart nor a bill may trust it.
- Three API servers on an etcd of one member are paid for and protect from little. An unknown number is not refused:
  sites made by the installer record none.

**Diagrams updated:** none.

**Files:** `internal/cloud/dbaas/{placement,holds,config,values,engines,service,autoscale}.go`, `internal/cloud/kamaji/{values,syncprovider}.go`,
`internal/cloud/billingresource/kubernetescluster.go`,
`internal/platform/externalservice/{dbaas,repo,service}.go`,
`internal/platform/project/{cloud_dbaas,cloud_kamaji,cloud_kamaji_ha,cloud_sandbox,clientcloud,clientpricing}.go`, `internal/platform/pricing/repo.go`, `internal/platform/mcp/tools_client.go`,
`web/client`, `docs/api.md`, `docs/managed-dbaas.md`, `docs/managed-k8s.md`.

## 2026-12-23: the platform run grows the tenants' etcd to three members

**What changed**
- In component "Platform runs" stage 9 has a step before the Application of `kamaji-etcd` (`internal/platformlife/etcd.go`): it
  reads the StatefulSet and etcd's member list, adds two members as learners, promotes them, and replaces members through
  the partition of the StatefulSet. It asks etcd through a pod with etcd's own image (`kamaji-system/proxcloud-etcd-tools`,
  `pods/exec`), which it deletes at the end.
- `etcd_switch.go` replaces the API servers of a tenant cluster: it pauses the TenantControlPlane, holds the Deployment
  (`minReadySeconds`, `progressDeadlineSeconds`, `paused`) with no time limit, and narrows the selector of the control plane's Service
  by `pod-template-hash`: to the old pods while the new ones start, and to the new ones before the Deployment stops the old ones. In
  between an EndpointSlice of its own (`<control plane>-proxcloud-agents`, owned by the Service) adds the new pods for the konnectivity
  port alone, and it asks each konnectivity server through the pod proxy (port 8134) whether it has an agent. Only the server's own answer counts as "none"; a question that fails is asked again. Kamaji writes its own selector again when it
  gets the cluster back. The annotation `proxcloud.io/etcd-endpoints` on the TenantControlPlane is the only state. The autoscaler's
  change of the requests uses it too, with the same two arguments.
- New objects on the platform cluster: the ValidatingAdmissionPolicy `proxcloud-kamaji-etcd-replicas` with its binding; on a site with
  one member also `proxcloud-single-control-planes`, which refuses a new TenantControlPlane with several replicas; and the
  volume `kamaji-system/proxcloud-etcd-snapshot`. New writes: the server, peer and root certificates of etcd in the two Secrets of the
  chart, signed with the CA in the first one, and `apiServer.extraArgs` and `addons.konnectivity.agent.extraArgs` of a KamajiControlPlane that has none.
- A replacement that was cut off is finished at the start of stage 9, before any wave. A control plane in deletion that a run had
  paused is let go in stage 9, in an off of the separate sandbox cluster (stage 7) and at a Remove.
- The run stops when etcd's ids are not the record's, or a member is missing that the record, the DataStore or the live Application
  names. The annotation `proxcloud.io/etcd-identity` on the StatefulSet accepts
  others by name.
- The portal reads `status.etcd` (`members`, `machines`, `nodes`) for a create with several control planes and for `SET_HA`. A run records
  `members` on every site before it changes the store, and `machines` and `nodes` at the end of the step, when three members are in service and
  the policy against several control planes is gone.
- The installer (`services-platform.sh`, stage 50) gives a new services cluster three members and leaves a store with one member at its
  chart and image. The growth is code of the platform run alone.
- New setting `spec.clusters[].etcdMembers`, new record `status.etcd`, new plan row `etcd.members`, new code `etcd_stopped`.
  The plan and stage 1 also read etcd's metrics through the API server's pod proxy.
- Renders of kamaji-etcd before chart 0.19.0 are unchanged.

**Why:** one etcd member made every restart an outage of all tenant APIs, whatever the number of their control planes. The
record alone cannot decide the member count: after a restore of the portal database it is behind, and an apply would take
voters away. So the live store counts, and the policy holds for every other writer. Kamaji stops old API servers while
the load balancers still send to them, and has no setting for that.

**Diagrams updated:** none (no container or relation of the diagrams changed)

## 2026-12-23: the plan of an upgrade says what customers notice

**What changed**
- In component "Platform runs" `effects.go` fills `Upgrade.Effects` from the rows of the plan, the members of etcd and what the
  installation runs of object storage and sandboxes. A move that replaces machines has none: its rows `roll/...` say it.
- The operator console reads the services with one replica from `GET /admin/cloud-resource` (`cp_replicas`, `replicas`), of the two
  providers the installation registered. No new route, right or read of a cluster.

**Why**
- The page said that tenant clusters and databases keep running. On a site with one member of etcd that is not true, and an
  operator could not see whom to tell.

**Diagrams updated:** none.

## 2026-12-23: PostgreSQL with three instances confirms a write on a replica (no new element)

**What changed:** `database-cluster` 0.6.2 sets `spec.postgresql.synchronous` (`any`, 1, `preferred`) on a CloudNativePG
`Cluster` of three or more instances (postgresql, and the backend of ferretdb). One and two instances are unchanged.

**Why:** CloudNativePG confirms a write before a replica has it, so a failover lost confirmed writes (#1200). `preferred`
and not `required`: writes go on when no replica is Ready, once the operator has taken the replicas off the list. Not
with two instances: CloudNativePG also waits for a replica that is Ready and cannot follow, and with a single one that
stops every write. `failoverQuorum` stays off: it can hold a failover back without end, and nothing in the portal shows
or ends that.

**Diagrams updated:** none; no container, call or credential changed.

## 2026-12-23: a platform upgrade restarts no tenant database

**What changed:** in component "Platform BOM and renderers" the Application of `cnpg` gets
`ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES` from chart cloudnative-pg 0.29.2 on; an apply of an older BOM renders as before.
The BOM keeps plugin-barman-cloud at 0.8.1, with no version to move from. In component "Platform runs"
`shortDatabaseStops` also sets `primaryUpdateMethod: switchover` on the customers' `Cluster` objects with several
instances, and asks again after the operator's wave when the operator was down before the upgrade. The installer's stages
40 and 50 give the operator the same setting. The type `Effect` (on `Upgrade`) is declared and not filled.

**Why:** a new operator created every database pod again, all at about the same time. Updated in place, PostgreSQL keeps
running. The plugin is a sidecar that in-place updates do not cover, so its move waits for a way to keep writes.

**Diagrams updated:** none (no deployed component or relation changed)

## 2026-12-23: an apply with an old record writes no chart

**What changed:** no container or relation. In component "Platform runs" stages 6, 7 and 9 first compare the chart versions
of the installation's live Applications on the seed with the run's BOM (`olderThanLive`), and end with `record_outdated`
when one that runs is newer. An upgrade run also compares the live
MachineDeployments (those of a separate sandbox cluster too, on the platform cluster) and the control plane with the settings in stages 1, 7 and 9, and ends with `unexpected_rollout` before it takes a
serving machine away (`takesAway`). In component "Platform installations" the plan route makes the same read (`Plan.NeedRecord`).

**Why:** the portal database is the only record of the platform's release. Restored from before an upgrade it named the
old BOM, and an ordinary apply put every chart back, the tenants' etcd included. What runs on the seed is the better
witness, and the upgrade to the build's own BOM is the repair.

**Diagrams updated:** none (no deployed component or relation changed)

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

## 2026-12-23: the machines that answer for the load balancer addresses

**What changed**
- The platform run names the node groups whose machines answer for the addresses of the platform cluster: the value
  `platform.metallb.nodeSelectors` of the chart `proxcloud-platform` 0.1.5, rendered into the L2Advertisement `services`.
  It is `system`, and with fewer than two machines there also `kamaji` and `dbaas` where they have a fixed size.
- A new installation has it from the start. An installed platform keeps every machine answering, also through the upgrade,
  until a run changes machines of a group that is not in the list.
- Stage 7 of that run puts the list in place and waits for its sync before it writes the change of the machines. It renews
  the seed ArgoCD's token for the platform cluster first, as stage 8 does, because that sync needs it.
- Stage 7 reads the speaker pods of the platform cluster. It deletes the last `system` machines with a ready MetalLB
  speaker only when a new one has it, and takes no group off while no `system` machine has one.
- New record: `status.clusters[].announcers`. When a restored portal database lacks it, stage 9 renders and records
  what the seed's Application names, and stage 7 waits for the sync of that before it changes machines. New plan row: `announcers`; the plan reads the Application `pc-platform` on the
  seed for it.

**Why**
- A MetalLB speaker that starts answers for every address until it has found the others, so every machine that joined
  `system`, `kamaji` or `dbaas` cut connections to all tenant cluster APIs and databases (#1202).
- Naming the machines moves addresses once and cuts connections to them, so an upgrade does not do it.

**Diagrams updated:** none: no container and no edge changes.

## 2026-12-23: the platform's own server builds have no user, and their faults stay in their goroutine (no new element)

**What changed**
- `pvePlanServer` (`internal/platform/project/cloud_writes_pve.go`) takes no user for a server the platform builds by
  itself, and names the system as the audit log does.
- The goroutines that work on a load balancer recover a panic into one error line (`lbRecover`).
- A quota reservation (`pveQuotaReservation`) names what the platform builds the server for (`holder`, the load
  balancer's id). A holder has one reservation: the next attempt replaces it.
- Whoever builds an appliance holds the lock `lb-build-<external id>` until the balancer's row names the VM
  (`lbBuildLock`). `lock.ShedLock.HoldWork` gives the build a context that ends when the lock is lost. A held lock is
  extended every quarter of its lease, so one failed write does not end the work, and a grant that took the lease's
  length is refused. A balancer is destroyed under the same lock (`lbDestroyIdle`): a cluster's release that finds a
  build at work is run again.
- A builder first removes the VMs that carry the balancer's tag and that its row does not name (`lbRemoveLeft`),
  before it looks for a place for the next one, and gives back the quota their builds held (`lbDropHold`); an apply
  does it for a complete pair (`lbSweepLeft`). A pass takes up the addresses the balancer holds and its row does not
  name (`lbClusterDesired`).
- On a `simple` zone the first appliance of a cluster's pair goes to the node with most of the workers that run
  (`lbWorkersNode`).
- The quota counts a server's disk from the `SERVER` row until its `VOLUME` rows exist (`pveUsageOf`), and a restore's
  demand counts it the same way. An appliance whose `SERVER` row cannot be written is removed (`pveBuildServer`).
- A public address is checked against `floatingIps` and allocated under one lock per project (`pveTakePublicIP`).
- The load balancer gateway's answer carries the Event `LoadBalancerNotReady` for a Service that is building while the
  balancer reads `ERROR`. The protocol does not change: a controller says the Events it is given.

**Why**
- Building a cluster's first load balancer ended the API process in a loop, and the reservations of the attempts filled
  the project's server quota (#1195).
- A process that stopped between a step in Proxmox or the address table and the balancer's row left a server or an
  address that was billed and served nothing.
- An appliance on another node of a `simple` zone reached no worker, and the balancer read `ACTIVE`.

**Diagrams updated:** none; no container, call or credential changed.

## 2026-12-23: a stable release publishes its version to the update receiver

**What changed:** the job `publish-update` of `docker.yml` starts `publish-update.yml` after the Release of a stable tag. It
sends `PUT /v1/proxcloud/release` with the identity token GitHub signs for the job. The receiver checks the token with
GitHub's public keys and takes a version only from this repository and this workflow file on `main`.

**Why:** the receiver is shared with the project's other apps, and some of them have no public GitHub releases. A token that
lives for minutes needs no stored key.

**Diagrams updated:** none; the receiver's row in c1-context.md says it.

## 2026-12-23: a restarting portal is no "not found" for sandbox-proxy, and is back sooner on Compose (no new element)

**What changed**
- `sandbox-proxy` (`internal/sandboxproxy/wake.go`) reads a 404 of the two wake routes as the portal's answer only when it
  carries the portal's whole error envelope. Any other 404 is answered `503` with `Retry-After` and is not remembered.
- The API image (`deploy/Dockerfile`) has a `HEALTHCHECK` that asks for its readiness every second during the first minute.
  The Compose stack takes those start settings from the image, so its file stays readable for every Docker version it
  supports; an Engine before 25.0 ignores them. Kubernetes ignores the instruction.
- `proxcloud-up.sh upgrade` reads the number of running server create jobs from `durable_job` for a warning before it
  takes the backup.

**Why:** Traefik answers 404 while the API's container is replaced. A paused sandbox or a function without an instance was
then "not found" for 10 seconds, and most of the time the API was away was the wait for the first health check (#1179).

**Diagrams updated:** none; no container, call or credential changed.

## 2026-12-23: short planned restarts of PostgreSQL databases

**What changed:** the database chart 0.6.1 sets `smartShutdownTimeout: 5` on every CloudNativePG `Cluster` and puts
`ScheduledBackup` and `Backup` in ArgoCD sync wave 1. In component "DBaaS" a change or a delete of a database, and the orphan sweep for one that
is still being deleted, end the ArgoCD sync that still runs (`EndSync` of component "Kubernetes API client"), and turning backups on moves a postgresql or ferretdb
database to the provider's chart. The sync reads each project's `Cluster` objects for the row's `shutdown_wait_seconds`. In component "Platform runs" an upgrade writes the same timeout on the customers'
`Cluster` objects before stage 9's first wave (`shortDatabaseStops`), the run's one write on a tenant's database. The
installer's stages 40 and 50 do so before they move CloudNativePG, and the app chart sets it on the portal's database.

**Why:** the operator's default waits 180 seconds for open connections and refuses new ones, and pooled connections
never end, so every restart took over three minutes. A direct patch and not a
chart bump: a bump would break the rule that a database keeps its chart pin, and can restart other engines. The wave
holds the first backup until the instances have the backup sidecar. ArgoCD reads no newer spec while a sync waits for a wave, and
starts no delete, so without the end of that sync a database that cannot start could be neither repaired by a smaller size
nor removed. The console states the live wait: until the platform upgrade it is 180 seconds, whatever the portal's release.

**Diagrams updated:** none (docs/architecture/c4/c3-components.md, rows "DBaaS" and "Kubernetes API client")

## 2026-12-22: cluster autoscaler in the cluster chart

**What changed**
- New container "Cluster autoscaler", rendered by chart `proxmox-kamaji-cluster` 0.2.0 (`templates/autoscaler.yaml`)
  for a cluster with a node group that autoscales: the upstream image of the cluster's Kubernetes minor, one
  Deployment per cluster, next to that cluster's Cluster API objects. For a tenant cluster and the platform's separate sandbox cluster that is the platform cluster, for the platform cluster the seed. It reads the scaled cluster through its
  admin kubeconfig and changes `spec.replicas` of the cluster's MachineDeployments through the scale subresource with a
  ServiceAccount of its namespace; its Role has no `delete`. On the platform cluster a CiliumNetworkPolicy lets it reach DNS, the
  control planes of its namespace and the API server only.
- An autoscaled MachineDeployment is rendered without `spec.replicas`: the count belongs to the autoscaler and Cluster
  API's webhook, no longer to the Application.
- `proxcloud-capmox` `v0.9.2-pc.2` compares the VM's SMBIOS UUID (or its name) with the machine's before it deletes a VM,
  again on the client's last read before the delete (`DeleteVM` takes the comparison as an argument), and sends no second
  delete while a task runs on it.
- `test/autoscaler` and `autoscaler.yml`: the rendered autoscaler against the real Cluster API core in kind, every night.

**Why**
- Node groups had a fixed size: pods that did not fit waited for a person, and idle machines were paid for. The
  upstream autoscaler with Cluster API needs no code of ours to add and remove machines, and removing one takes the way
  of an upgrade: drain, detach, delete.
- Machines that come and go make a reused VM number likely, and the provider deleted by number alone.

**Diagrams updated:** C2b (Proxmox cluster and storage tiers): the edge from the services cluster to itself for the autoscalers, and the
table row "Cluster autoscaler".

## 2026-12-22: the portal's side of node group autoscaling

**What changed**
- `internal/cloud/kamaji`: a node group may autoscale (`NodeGroup.Autoscale`, `Min`, `Max`). The values then hold each
  Proxmox node's share of the minimum and of the maximum (`LowerMax`); the size is read from the MachineDeployments
  (`LiveReplicas`, which also says what is not Ready, from the same list; `ReadLive`: one list over the whole management
  cluster). The later pass of the cluster sync gets a
  second step, `settleAutoscale`: it lowers the shares of the maximum as machines leave, brings the shares of the minimum
  back after a move to other nodes, and starts an autoscaler again that a suspension paused.
- `internal/platform/project`: placement of such a group starts from what runs; the quota counts it at its maximum, and
  `kamajiReserve` holds the room up to the maximum against everything else of the project, read off the clusters' live
  values, on every Kubernetes provider over the same Proxmox. A create and an edit hold what they add as a server create
  does (`pveQuotaReservation`) until the row or the values are written. `CSIDiskQuota` checks under the same database lock
  and counts those holds, and the other checks read the CSI gateway's registry (`csiVolume`).
- `PlaceLock` (was `kamajiPlaceLock` alone): one lock per Proxmox provider for every decision that gives a node's room
  away: a cluster create and edit, a server create, the second node of a protected server and what a platform run holds.
  Whoever takes it reads the provider again. A server's node is on its reservation (`pveQuotaReservation.node`) before the
  lock is released, and `pveQueuedServers` counts it from there on.
- `ReadLive` and `LiveReplicas` read what the autoscaler may still do by the limits on the MachineDeployments, not only
  what runs: room is given back when ArgoCD has applied the values, and a node that a group leaves counts at its share of
  the maximum for the worker addresses.
- The maximum is held on the Proxmox nodes too: `kamajiPendingWorkers` counts it for every cluster placement and, new,
  for a server create (`pvePlanServer`), over the Kubernetes providers of the Proxmox provider (`kamajiClustersOn`). So a
  server create reads a management cluster: a new use of an edge that exists. Only of a provider where a group was ever set
  to autoscale, which a create and an edit record before they write one (new collection `kamajiAutoscale`,
  `kamajiMarkScaled`); `kamajiReserve` goes by it too. A recorded provider that cannot be read refuses the placement,
  whatever the clusters' rows say.
- What is decided and not built is read before the VMs (`pveQueuedServers` and `PendingVMs` answer a function over the list
  that is read after them), and reservations before rows (`pveHeldAndRows`): what is finished in between is in one of the
  two. Under the place lock the quota check and the placement of a request share one read of a management cluster
  (`kamajiReadOnce`), so the server create of a project whose clusters may grow takes its quota there and not before it. The
  rows that stand for unbuilt servers are not marked running, so `pve.CommittedMem` adds them to what the node uses.
- The limits on the MachineDeployments count for the quota as for the placement until ArgoCD has applied less
  (`kamajiClusterDemand`; `kamajiUnapplied` for the cluster's own next edit, in number and in size), also those of a group that left the values (`kamaji.ClusterValues.Groups`). The
  later pass of the sync deletes such a group's objects when an autoscaler still sizes them.
- A move to other nodes is checked against the worker addresses with every group at its maximum (`kamajiAddresses`).
- `pve.Service.PendingVMs`, set by `cmd/api`, gives the same workers, and the servers being made, to two more readers (`HeldMem`): the choice of the node
  a protected server fails over to, and the platform's Check row `capacity`.
- `internal/cloud/pve`: `ReserveMem` adds `config.reservedPlatformMemory`, what the platform's own groups may still grow
  into, to the memory kept for failovers.
- `cmd/api`: a suspension calls `kamaji.Service.PauseAutoscalers` before it pauses the project's VMs; an operator's
  disable (`internal/platform/admin`) walks a second time after the status is written.
- `internal/cloud/sandbox`: `CheckCapacity` lets a create through that one machine more would take, up to
  `config.sandbox.maxMachines` of the Proxmox provider.
- `internal/platform/admin`: an operator's save of a provider takes the keys a platform run writes for its autoscaled groups
  from the locked row (`writeProvider`), not from the request.
- No new right on any cluster, no new environment variable, no migration.

**Why**
- The size of an autoscaled group belongs to the autoscaler. Every decision of the portal that took the stored count for
  the size (placement, the delete of a replaced MachineDeployment, the status, the quota) would have drained nodes,
  reported a settled group as unsettled, or let two requests take the same room.
- Cluster API's Proxmox provider checks a node's memory only against the VMs its token sees, which for a tenant are the
  tenant's own. Without room held by the portal a cluster would grow into the memory of other customers.
- An autoscaler that runs while a project's VMs are paused adds billed machines for their pods.
- The autoscaler acts on pods that wait: a sandbox refused at once would never make it add a machine.

**Diagrams updated:** none (the autoscaler itself and its edge came with the cluster chart's entry).

**Files:** `internal/cloud/kamaji/{config,values,service,syncprovider,progress}.go`,
`internal/platform/project/{cloud_kamaji,cloud_kamaji_create,cloud_kamaji_placement,cloud_quota_pve,cloud_quota_reserve_pve,cloud_writes_pve,cloud_server_job_pve,cloud_protect_pve,cloud_sandbox}.go`,
`internal/cloud/sandbox/{capacity,spec,startup,netguard}.go`, `internal/cloud/syncjob/sandboxgate.go`,
`internal/platform/externalservice/{kamaji,proxmox}.go`, `internal/platform/admin/{externalservicemut,platform_site,platform_sandbox}.go`, `internal/platform/mcp/tools_client.go`, `cmd/api/main.go`,
`docs/managed-k8s.md`, `docs/managed-sandbox.md`, `docs/managed-functions.md`, `docs/data-model.md`.

## 2026-12-22: the platform run and the autoscaler

**What changed**
- The platform run (`internal/platformlife`, `autoscale.go`) writes a minimum and a maximum per machine group into the
  values of the Applications `pc-platform` and `pc-sandbox`, and no count for a group that autoscales. It reads the live
  size from the MachineDeployments where it compared the machines with the settings.
- New calls of the run: a merge patch of `autoscaler.paused` on `pc-platform` around a replacement of the machines, read
  back through the autoscaler's Deployment and pods on the seed; and, once for a `kamaji` group that autoscales, a merge
  patch of `kamajiControlPlane.resources` on each customer cluster's Application on the platform cluster. The same pause
  stands around an apply that lowers a maximum or gives a group other nodes.
- New provider settings a run writes: `config.cluster.controlPlaneRequests` (Kubernetes provider), and
  `config.sandbox.maxMachines` and `config.reservedPlatformMemory` (Proxmox provider). The last is the memory per node
  between the minimum and the maximum of the groups; the portal's placement keeps it free. The run's hook for the sandbox
  settings of that provider writes it.
- The Check row `capacity` reads the VMs with the portal's token as well, and what customers' clusters hold for nodes that
  do not run yet, for the maximum alone. It compares memory, not machines (`status.*.autoscale.*.memoryMiB`), and refuses a
  new maximum when a read fails, and when the portal's connection to Proxmox cannot be opened. Without a group that
  autoscales it makes none of these reads. What is held is the maximum less the machines of the minimum that run on the node
  then, so `holdMemory` reads the VMs; a group the settings dropped keeps its part until its record is gone.
- Stage 7 begins with `holdMemory`: the capacity check once more (`Runner.Capacity`) and the write of
  `config.reservedPlatformMemory`, under the portal's place lock of the Proxmox provider (`Runner.PlaceLock`). Stage 11
  takes that lock before each look for control planes without requests, so that a cluster create which read the
  provider before stage 10 is in the list.
- A node that left a group of `pc-sandbox`: the run deletes its MachineDeployment on the platform cluster, once ArgoCD has
  synced, and records nothing before the machines are gone.
- New record: `status.clusters[].autoscale`, `status.clusters[].autoscaler`, the same two in `status.sandbox`, and
  `status.tenantsBaselineAt`.

**Why**
- The count belongs to the autoscaler while the bounds, the order of an upgrade and the moment a group may shrink belong
  to the run. A hosted control plane without requests takes no room for the scheduler: its group would never grow and
  always shrink.
- The autoscaler's machines are placed by the Proxmox provider of Cluster API, which sees the platform's VMs only. So the
  room for them is held where every other placement is decided, in the portal.

**Diagrams updated:** none here; the autoscaler container came with the cluster chart's entry.

## 2026-12-22: the portal sets up the CSI gateway's Proxmox token, and existing clusters get block volumes (#1163)

**What changed**
- `csigw.Tokens` (`internal/cloud/csigw/token.go`) makes the gateway's Proxmox token `csi@pve!gateway-<8 hex>` with the
  portal token, writes its ACL rows (`pve.Client.GrantCSIGateway`) and saves the pair on the provider row. Every mint of
  a cluster's credential (create, enable, migrate) goes through it and grants the project's pool first; all of it runs
  under one advisory lock per provider, a session lock outside the portal's main connection pool. A save whose outcome
  is not known deletes neither token.
- `csigw.Handler` reads a task's status with the portal token when Proxmox refuses it to the gateway's: a task started
  before the token was replaced is the old token's.
- `project.MigrateClusterCSI` revokes the old controller's token only after the new controller's first call.
- `csigw.State` (`state.go`) is the one answer to "do clusters get block volumes, and why not": the Check's row
  `block-volumes`, `GET /admin/service/{id}/block-volumes`, the run's item of stage 10 and the enable action use it.
- `platformlife.Runner.BlockVolumes`: stage 10 of a first install makes the token, a later run reports.
- `project.EnableClusterBlockVolumes`: StorageClasses for an existing cluster, as an operator's route and as the
  customer's cluster action `ENABLE_BLOCK_VOLUMES`. It reads the tenant cluster's API as the CSI migration does.
- `kamaji.Service.PatchClusterApp`, the one way every change of a cluster goes, refuses an Application that is being
  deleted and sends the uid it read, so an apply never makes one. It reads the Application again after the apply: one
  whose delete started meanwhile is `ErrNoCluster` too, and one that cannot be read is an error, not a success. The enable
  reads it once more after the tenant cluster's API, and the move at its end, whatever those said. After a cluster deleted
  meanwhile the enable and the move finish it with the sweep's own checks (`FinalizeCluster`) before they release the
  credential they made.
- `kamaji.validateAddonChartTransition` answers a typed `409`, so a chart that cannot serve a cluster's controllers is no
  longer reported as a failed backend.
- The gateway records `csiGatewayCredential.lastSeenAt`. `EnsureSelfSigned` signs a new certificate with the same key when
  the URL's host changes.
- A save of a provider row keeps the token pair the row holds at that moment (`admin.Handler.saveService`).

**Why**
- Only the installer made the token, so a platform set up from the console had no block volumes, silently, also with the
  listener on; and a cluster made without them could not get them.

**Diagrams updated:** `c2-containers.md` (the token's relation). No new container or component.

**Files:** `internal/cloud/csigw/`, `internal/cloud/pve/access.go`, `internal/cloud/kamaji/csimigrate.go`,
`internal/cloud/kamaji/addons.go`,
`internal/cloud/kamaji/service.go`,
`internal/platform/admin/blockvolumes.go`, `internal/platform/admin/externalservicemut.go`,
`internal/platform/project/cloud_kamaji_blockvolumes.go`, `internal/platform/project/cloud_kamaji_create.go`,
`internal/platformlife/cluster.go`, `cmd/api/main.go`, `deploy/compose/proxcloud-up.sh`.

**Not verified:** on a lab. The token, its rows, a rotation during a create and during a provider save, and the enable
action run against a fake Proxmox, a fake management cluster and a real PostgreSQL (`TestBlockVolumes*`).

## 2026-12-22: The node leg command (#1167)

**What changed**
- `GET /admin/setup/proxmox-script?installation=<id>&leg=<address or empty>` (`internal/platform/admin/pveadmin.go`)
  answers the root command that gives a Proxmox node an address of its own on the platform bridge and keeps it over
  network reloads. `platformlife.Installation.LegScript` (`nodeleg.go`) reads the SDN zones and vnets with the portal
  token and refuses a layout or an address the command is not for; `pve.LegScript` (`legscript.go`) writes the script.
- The script stops before any change where `arp_ignore` would leave a `/32` unanswered, and where a leg file that it
  would replace holds a line that is no part of the leg, where another file holds a part of a leg, and where another
  policy rule uses table 140. Every network reload puts the leg's SNAT rule first in `POSTROUTING` again. The undo stops on a read that fails and on a file that is not as the command wrote it.
- Step 3 of the Managed services page shows it (**Node leg command**).
- No new container, credential or connection: the operator runs the command, the portal holds no root access.

**Why**
- The leg was a set of commands in the docs that every SDN apply undid, so a customer's new network cut every tenant
  cluster and database off the platform.

**Diagrams updated:** none.

## 2026-12-22: No SDN apply while it would remove a node's hand-made leg (#1167)

**What changed**
- `pve.Service.BeforeApply` (`internal/cloud/pve/applyguard.go`), called by `ApplyAndWait` and by its callers before
  they stage: refuses (`ApplyRefused`) while a node reports `error <bridge>`, or an SDN configuration that is too old,
  for the platform vnet (`GET /nodes/{n}/sdn/zones/{zone}/content`), has an unapplied network edit (`changes` of
  `GET /nodes/{n}/network`) or cannot be read, and while a zone or vnet has a staged edit that is not ProxCloud's
  (`GET /cluster/sdn/zones` and `/vnets` with `pending=1`). New reads with the portal token and the rights it has; no
  new container or credential. Proxmox reports one stanza of a bridge only, so a leg on a bridge with any other `iface` stanza
  on the node is not seen.
- The installer asks before its own SDN applies: `installer/playbooks/tasks/sdn-apply-check.yml` in stage 55
  and in `70-add-node.yml`, decided by the filter `pc_sdn_apply_problem`. It looks for a leg on `services.network.bridge`
  only.
- `Service.LegBridges` and `Service.ApplyGuardOff` are set where `cmd/api` builds the service, from the managed-services
  installations of all providers (`platformlife.Store.LegBridges`: two providers can be the same cluster) and the
  provider's `config.network.applyGuard`. A services cluster that the installer built has no installation record, so no
  leg is looked for there. `Installation.legZone` is the one condition of the guard and of the node leg
  command: a vnet of a VLAN zone, and tenant traffic that a node translates.
- The sync job stores the answer as `config.networkChanges` (`checkNetworkChanges`, under the `sdn-apply` lock, so a
  change in progress is not read as a stale node): alert, audit rows, a red row on the
  provider's page, an item in the setup status.
- The `sdn-apply` lock is held with `ShedLock.Hold` (extended while the holder works), and an apply is waited for 10
  minutes at most. `Client.HasPendingSDN` had no caller and is gone.

**Why**
- An apply reloads the network of every node. That removes an address added by hand, so one customer's new network cut
  every tenant cluster and database of a one-node site off the platform.

**Diagrams updated:** `docs/architecture/c4/c4-code.md`, sequence (b) create network, and the tables of C4.1;
`docs/architecture/c4/c3-components.md` (Networks and isolation, Sync job).

## 2026-12-22: the portal asks for the newest version once a day

**What changed:** a new external system, the update receiver (a service of the project; its code is private and not in
this repository), and one call to it from the API (`internal/updatecheck`, started by `cmd/api/main.go`). The
table `updateCheck` holds one row: the installation's random id, the switch and the time of the next request. Every replica
looks every 10 minutes; the scheduler's lock and one `UPDATE … WHERE next_at <= clock_timestamp()` let one of them ask. `GET` and
`PUT /api/v1/admin/update-check` serve the operator console. Each release has its own signing
key, HMAC of a master key and the version: `update_check_key.py` derives it on a release tag, it enters `deploy/Dockerfile`
as a build secret, and `internal/updatecheck/maskkey` writes it masked into the source before the compile. The receiver
derives the same key. It counts an id from its second day on and keeps jumps of new ids apart. It keeps one row per
installation and day for 90 days, and sends those of counted installations to PostHog (US cloud) under the hash of the id.
The receiver is shared with the project's other apps: the app is in the path (`/v1/proxcloud/check`), each app has a master
key of its own, and every row carries its app.

**Why:** operators did not learn that a newer version exists, and the project did not know how many installations run. The
request carries nothing about the site, waits 24 hours after the first start and can be turned off
([docs/update-check.md](../../update-check.md)). It does not use the scheduler's cron, which is off by default.

## 2026-12-22: PR #1126 ended server snapshots and protection reach the charge

**What changed**
- Billing rating path, behaviour change, no new element: a write of a server's row that ends a snapshot or its
  protection also writes a `SERVER_ADDON` row to `cloudResourceHistory` in the same transaction
  (`internal/cloud/server_addons.go`), and `GetArchivedBillingResources` gives it to the server provider for that one
  line. Writers of a server row (sync, refresh, rename) merge these add-ons under the row lock.

**Why**
- They live in the server's data, so removing one between two charges erased what it still owed (#1109).

**Diagrams updated:** c4-code.md (C4.4 table, the server create and bill sequence)

## 2026-12-22: the platform BOM moves cert-manager, Cilium and proxmox-csi

**What changed:** no component, container or relation. The platform BOM pins cert-manager v1.21.4 (seed and platform
cluster), Cilium 1.19.12 and proxmox-csi-plugin 0.5.17 from the chart mirror, each with the version of the 0.16.0 BOM in
`upgradeFrom`, and the installer's `versions.yml` follows. In component "Platform installations" the plan's row of a Cilium or
proxmox-csi move says what restarts (`thirdPartyRestarts`), and a chart whose installed version is not in `upgradeFrom`
names the versions it moves from. `TestThirdPartyMoveRenders` also refuses a changed immutable field.

**Why:** proxmox-csi 0.5.17 stops formatting a disk that is not ready; Cilium 1.18 to 1.19 is the one minor step
upstream allows on the way to a version that lists Kubernetes 1.36; cert-manager v1.21.4 is a security patch. The BOM keeps
the Kubernetes pins of 0.16.0 because a third-party chart moves only in an upgrade that replaces no machine. Cilium needs no
values delta: `upgradeCompatibility` changes nothing in the render.

**Diagrams updated:** none (no deployed component or relation changed)

## 2026-12-22: the platform BOM moves Kamaji, etcd and the database operator

**What changed:** the platform BOM pins Kamaji and its CRDs 26.12.4-edge, kamaji-etcd 0.19.0 with etcd v3.6.18 and
cloudnative-pg 0.29.2, each with the version of the 0.16.0 BOM in `upgradeFrom`. The first
two rows of `thirdPartyDeltas` give the Kamaji controller its own resources and no telemetry, and give kamaji-etcd the
etcd image and a defragmentation schedule. In component "Platform BOM and renderers" the renderer places the
defragmentation pods on the `kamaji` group. In component "Platform installations" the plan's row of `kamaji-etcd` says
what stops. `bom_verify.py` reads an image in Helm values. The installer's stage 50 sets
the same values. In component "Platform runs" (`internal/platformlife/cluster.go`) a wave applies the components after a
`*-crds` one only when that one is in, and an Application that is Synced while its last sync was of another source counts
only after a comparison the run asks for (`compareAgain`, kept in the stage's receipt). Stage 9 of an upgrade that moves Kamaji begins with
`kamajiroom.go`: it applies the Application of the installed Kamaji version with the target's resources, marked with the annotation
`proxcloud.io/room-for-release`, and waits for the controller before it notes the tenants. New at run time: a CronJob that Kamaji makes in `kamaji-system`; gone: Kamaji's calls to
`telemetry.clastix.io`.

**Why:** etcd's users and roles separate the tenants in the shared etcd, and two faults in that check are fixed only in
3.6.18, which no chart ships yet. The Kamaji chart's default limits restart the controller in a loop (#1094),
and the waves before Kamaji's own need the installed one.
kamaji-etcd's DataStore has a field that only the new CRDs know: applied together with them, ArgoCD failed to compare it
and then reported the new version Synced with the old etcd running.

**Diagrams updated:** none (no container or relation of the diagrams changed)

## 2026-12-22: a platform upgrade moves the Kamaji CRDs and the backup plugin

**What changed:** no component, container or relation. Component "Platform installations": `thirdPartyMoves` gains
`kamaji-crds` and `barman-cloud` (`plugin-barman-cloud`) on the platform cluster, and `thirdPartyImpact` says per chart
what a move of `cnpg`, `barman-cloud`, `kamaji-crds` and `kamaji` restarts. Component "Platform BOM and renderers":
`BOM.Validate` holds `kamaji` and `kamaji-crds` to one version with the CRDs in the earlier wave, and `Applications`
renders `pc-platform-kamaji-crds` with ArgoCD prune off.

**Why:** Kamaji and its CRDs must move together and in that order, and a pruned `TenantControlPlane` CRD would delete
the control plane of every tenant cluster. The operator must read before confirming what a move restarts.

**Diagrams updated:** none (no deployed component or relation changed)

## 2026-12-22: PostgreSQL images on Debian 13 for new databases

**What changed**
- `deploy/charts/database-cluster` 0.6.0: `postgresql.osBase` selects the image map. `trixie` holds 15.20, 16.16, 17.12
  and 18.7 (`standard`, by digest). Without the key the map is frozen at the Debian 11 images of 0.5.1 to 0.5.3.
- `internal/cloud/dbaas`: a new database gets `osBase`, only for a chart that reads it; a restore takes the base of its
  source, read before the first write; a chart pin that would take a database back to Debian 11 is refused. A retired
  version (PostgreSQL 14) is refused for a new database only. Rows and chart pins carry a `notice`.
- `deploy/charts/proxcloud`: the portal's database runs `18.7-standard-trixie`.

**Why**
- Upstream no longer builds the plain tags, and the November fixes exist only on Debian 12 and 13. Another Debian
  release has another glibc and ICU: an ICU index made on Debian 11 failed `amcheck` on Debian 13. So no existing database may
  change its base without its owner.

**Diagrams updated:** docs/architecture/c4/c3-components.md (DBaaS row). No container or sequence change.

## 2026-12-22: Both consoles show the version of the portal

**What changed**
- `internal/version` holds the version of the running API build. The image build stamps it with the release tag or the
  commit; a build without a stamp says `X.Y.Z-dev`.
- `GET /admin/me` answers it to operators, and `GET /init/{projectId}` to customers unless
  `platformConfiguration.branding.showVersion` is false. Both consoles show it at the foot of the sidebar.

**Why**
- Nobody could read from the portal which release runs: every image, a release's too, only knew `X.Y.Z-dev`.
- The version is in answers that need a sign-in. The public platform configuration and the consoles' static files do
  not carry it.

**Diagrams updated:** c3-components.md (Platform config row).

## 2026-12-22: Admin API delete of organizations and projects

**What changed**
- `adminapi` serves `DELETE /projects/{id}` (through `project.Service.DeleteNowIdempotent`, the deletion job's flag) and
  `DELETE /organizations/{id}` (through `org.Repo.DeleteOrganization`, which the operator console and the customer API
  now call too). The admin MCP toolset gains `delete_project` and `delete_organization`.
- `org.Repo.InOrganization` is the one way to write a row that names an organization: the existing advisory lock
  `org-members:<id>` plus an existence check in the write's transaction. Project creates and moves, member, invitation and
  role writes and the SSO writers go through it.
- `TeardownProject` gains the invitations leg (`projectinvite.Repo.DeleteForProject`, wired in `cmd/api`, a failure
  retries the pass) and removes four more kinds of per-project rows. The deletion job finishes `DELETED` projects whose
  document stayed, and keeps one that still has cloud resources on record.
- A project's organization is written by a move alone (`project.Repo.MoveIfStatus`, the console's project update). The
  customer's billing profile change (`project.Repo.ChangeBillingProfile`) and the console's update write only while the
  project is still in the organization of their read.

**Why**
- The Admin API answered `405` for both deletes, and the consoles' organization delete left invitations, roles and
  claimed domains behind. A check and a later write could also put a project or a domain into an organization deleted in
  between.

**Diagrams updated:** `c4-code.md`, sequence (c) (the invitations leg). Component rows in `c3-components.md` (Organization,
Public admin API, Teardown) and the invitation cleanup in `project-invite-outbox.md`. No container, store or external system
changes.

## 2026-12-22: PR #1125 Installer gateway MAC announcements over optional SSH

**What changed**
- Stage 60 and `add-node` can use the installer inventory's SSH credentials and root privileges on Proxmox nodes to
  persist and verify the gateway MAC workaround. Unverified nodes get manual instructions; the installer continues.

**Why**
- `simple` SDN bridges can change MAC when a guest port leaves. The gateway announcement needs a node-local setting
  that the portal's Proxmox API credential cannot set.

**Diagrams updated:** `c2-containers.md` (C2c and the component table).

**Files:** `installer/playbooks/gateway-arp.yml`, `installer/playbooks/60-register.yml`,
`installer/playbooks/70-add-node.yml`, `docs/architecture/c4/c2-containers.md`.

## 2026-12-22: PR #1123 Project API exposes server backup create eligibility

**What changed**
- The project API and Setup status apply the backup create path's rule to the last storage detection: shared,
  accepting backup content and active on at least one node.
  The customer console uses a separate create capability and keeps existing archive actions available.
- Files: `internal/cloud/pve/{backup,capability}.go`, `internal/platform/project/clientcloud.go`,
  `internal/platform/admin/setupstatus.go`, `web/admin/src/pages/setup/NetworkStorage.tsx`,
  `web/client/src/lib/hooks.ts`, `web/client/src/pages/servers/ServerDetailPage.tsx`.

**Why**
- A configured store can hold old archives even when the API refuses to create new ones there.

**Diagrams updated:** `c3-components.md` (Server backups row).

## 2026-12-22: VM catalog refusals are typed, and a refused rollback is stored

**What changed**
- `internal/templateupdates` (`catalog_*.go`): every catalog refusal is a `catalogCode`. The HTTP mapping, the audit and
  `GET …/template-updates/catalog` read the code through `errors.As`; an error without one reads `catalog_check_failed`
  and its cause goes to the API log.
- The catalog state row (`templateCatalog`) gained `refusedCandidate`: the signed catalog that was refused as a downgrade (an
  upload in `follow` mode) or as an equivocation (an upload or the target of a serial reset). The status reports it as `alert`.
- The catalog mirror client follows a `WWW-Authenticate: Bearer` realm for its anonymous pull token, on the mirror's own
  `https` host and port only. No new outbound address and no credential.

**Why**
- A wrapped refusal answered 503, a rollback handed to an operator left no mark on the page, and mirrors without a fixed
  `/token` could not be read (#1003).

**Diagrams updated:** none (no container, component or relation changed).

## 2026-12-22: Functions: read followed tags from the public registries

**What changed**
- `internal/cloud/function/resolve.go`: `RegistryResolver`, the digest resolver of `TagSync`. It reads a tag's manifest
  digest from Docker Hub, GHCR or Quay with an anonymous token. The API and token addresses are a table in the code.
- `internal/platform/project/cloud_function_follow_scan.go`: `FunctionFollowScan`, run by the new scheduler job
  `functionFollow` (`25,55 * * * * *`). It lists the functions that follow a tag, reads each image once per run, and
  hands a changed digest to `startFollowDeployment`. Bounded per registry and run; pauses an unavailable registry.
- `tagFollowTarget` refuses a function with registry credentials, in the scan and again in the claim's transaction.
- New relation: the portal reads the public registries. Unused until a route lets a function follow a tag.

**Why**
- The repository and tag are a customer's words. Choosing a fixed address by them, instead of connecting to what they
  or the registry's answer name, keeps the portal from being sent to another host. A `HEAD` request is asked first:
  Docker Hub does not count it against the pull limit of the address the machines may share.
- The end of the retries keeps an image that never starts from pushing the deployments to roll back to out of the
  history. The wait between rollouts only slows down a tag that moves all the time.

**Diagrams updated:** `c1-context.md` (the public image registries), `c3-components.md` (the row "Functions, portal
side")

## 2026-12-22: Platform-managed database backups for every backup-capable engine

**What changed**
- `internal/cloud/dbaas`: the platform-managed store no longer requires a PostgreSQL-only catalog. FerretDB, MariaDB and
  MySQL databases get the same policy marker, retention range, project bucket and limited user. The marker is
  `platform-db-v1`; `platform-postgresql-v1` on existing PostgreSQL Applications is read as the same policy.
- `CheckRestoreSource` (was PostgreSQL only) reads the source Application before a restore of any engine: engine,
  catalog version, store and sync state. For MySQL it also reads the named `PerconaServerMySQLBackup`.
- A MariaDB restore no longer asks for binlog replay: the chart sets no `spec.pointInTimeRecoveryRef` on a source, so
  there is no archive to replay and the operator would retry forever. It lands on the last physical backup.
- `SET_BACKUP` with `enabled: true` wires an older database of any of these engines (no marker, no backup block), not
  only PostgreSQL: namespace fence, project credentials, then marker and block in one patch.

**Why**
- The platform registers one Databases provider and always gives it the internal store, so a second engine made the
  whole provider invalid. The other engines were restored after a check of the cached row alone, which let a source of
  another version or location through.

**Not wired yet** (from the operators' sources and the chart, not tried on a cluster)
- MySQL backups: the Percona backup Job calls the database pod on 6450, which the default deny and the chart's
  NetworkPolicy block because the Job's pod does not carry the database id.
- MySQL restores: the Percona operator lists the backup in the store from its own namespace, which `StoreFencePolicy`
  does not admit. mariadb-operator would need the same for a binlog replay.
- Both rules must land before MySQL is offered on a platform.

**Diagrams updated:** docs/architecture/c4/c3-components.md (DBaaS row). No new container, external call or network
rule. The database pods and the operators' backup and restore Jobs run in the project's database namespace, which the
egress fence and the store's ingress fence already let reach the store.

## 2026-12-22: a database engine's operator as an optional platform component

**What changed:** component "Platform installations" gains `databases.go` and the setting `spec.databases.engines`. The
BOM has one new optional component on the platform cluster, `mariadb-operator` (feature `db-mariadb`, node group
`dbaas`, namespace `mariadb-operator`, wave 4), rendered only for an installation that names `mariadb`. A run records
the engine in `status.databaseEngines` before it applies the operator and refuses a namespace or CRD it did not make;
`tenantGate` also waits for the operator once a run has finished installing it. The databases provider and its catalog are unchanged (PostgreSQL only).

**Why:** the database chart already has templates for more engines, and their operators had to be installed by hand.
As a BOM component an operator has the platform's pins, health gate and upgrade plan, and a site that does not ask for
the engine does not run it. Each later engine is one row in `databaseEngines`, one BOM component, its values and its
allow-list row.

**Diagrams updated:** none (the operator is an optional component inside the platform cluster; no container or relation
changed)

## 2026-12-22: admin API delete design for organizations and projects (proposed)

**What changed**
- Docs only, no code: `docs/admin-api-delete-organization-project.md` proposes the
  `DELETE /admin-api/v1/projects/{id}` and `/organizations/{id}` semantics (preconditions,
  refusals, what billing and audit keep, MCP tools, UI, tests, lab drill). Status: Planned.

**Why**
- The Admin API answered `405` for both deletes while console and customer API each had
  their own partial path; one designed behaviour, unknown ids `404`.

**Diagrams updated:** none (index row added in `README.md`; routes are not yet in the C4
component tables).

## 2026-12-22: Sandbox create refuses a request that cannot fit with 409

**What changed**
- The Sandboxes component reads Nodes and Pods once before a create and refuses a sandbox whose GPU, CPU or memory
  request cannot fit any eligible sandbox node with 409 (`sandbox.ErrNoCapacity`), beside the existing GPU pool
  check (`internal/cloud/sandbox/capacity.go` `CheckCapacity`, called before a runtime pin is committed). The check is advisory: the scheduler stays the
  authority and a read failure falls back to the old Pending path. No new container, call, credential or route.

**Why**
- A create that could not fit was accepted and waited Pending until the startup budget answered 503 (#1042).

**Diagrams updated:** docs/architecture/c4/c3-components.md (Sandboxes row: CPU/memory fit check at create).

## 2026-12-22: ADR 0009 A12: database engines as optional platform components

**What changed**
- ADR 0009 gains amendment A12: FerretDB, MariaDB, MySQL (Percona Server) and Valkey (beta) are offered as optional
  platform components — the operators `mariadb-operator`, `ps-operator` and `valkey-operator` on the `dbaas` group as
  feature-gated BOM components (`db-mariadb`, `db-mysql`, `db-valkey`), taken from third-party charts through the
  chart mirror (`valkey-operator` from `valkey-io/valkey-helm`, BSD-3-Clause, once the mirror's licence rule admits
  that licence), FerretDB as a catalog setting over CloudNativePG; platform-managed backups to the internal store with
  per-project buckets under a generic `platform-db-v1` marker that also accepts the old `platform-postgresql-v1`;
  refusal to switch off an engine with live databases at the save and again in the upgrade run, which removes the
  operator's Application once none is left; the installer path unchanged (console-managed installs only for the new
  engines); new operator charts follow the three-step mirror procedure, and the planner gains an allow-listed
  upstream-to-mirror move for the pin PR.

**Why**
- The engines already had chart templates but only CloudNativePG was in the BOM; optional BOM components bring every
  operator under the same selection, upgrade, health and backup rules as the rest of the platform, without running an
  operator a site does not offer.

**Diagrams updated:** none (documentation only; no component, relation or flow changed in this PR)

## 2026-12-22: customer API OpenAPI document and liveness path

**What changed**
- The `/openapi.json` stub became the embedded OpenAPI 3.1 document of the customer API routes (`internal/server/openapi.go`, `openapi.json`), held to the router by `TestOpenAPIParity`. The API port's liveness target is a new public static `/livez` route, asked by the `:8081` liveness probe.

**Why**
- Clients can discover the customer routes from the API itself; a liveness probe no longer depends on the document endpoint.

**Diagrams updated:** c2-containers.md (API surfaces), c3-components.md (Routers row).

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

## 2026-12-21: Platform Remove deletes the platform tokens it minted

**What changed**
- `internal/platformlife` Remove (`platformtokens.go`, stages `remove-seed` of both paths) deletes the two platform
  tokens `capmox@pve!capi` and `csi@pve!csi` when each carries this installation's comment mark
  `proxcloud:<installation id>` that the root command of step 2 (pve.EnrollScript) puts on the tokens it makes, with
  the ACL rows the portal token may modify (`pve.RevokePlatformTokens` on the portal token's `User.Modify` on
  `/access/groups/proxcloud-kube`; the rows on `/`, `/pool/proxcloud-system` and `/pool/proxcloud-seed` are not listed
  to it and stay as harmless `user.cfg` lines until its next write).
  A token of that fixed id with another comment (or none) is left in place; a token already gone sends no delete; a
  portal token that may not list them (no `User.Modify` on `/access/groups/proxcloud-kube`) notes them `not checked`
  and does not fail the Remove; any other failure ends `remove-seed` with `platform_token_delete_failed`. Items
  `token-capi` and `token-csi` on the `remove-seed` stage. No new component, route or credential; no new Proxmox right (the portal
  token already holds that grant to mint tenant cluster tokens).

**Why**
- A Remove left the tokens behind, so a new install on the same Proxmox cluster could not enroll: its root command
  stopped on both tokens, which carry the old installation's comment and whose secret the portal does not hold
  (#1041). Deleting exactly the tokens carrying this installation's comment keeps a foreign token of that fixed id
  untouched.

**Diagrams updated:** none (no container, component or relation changed; c3-components.md "Platform runs" row text
updated).

## 2026-12-21: Server power actions answer at Proxmox task acceptance (#1044)

**What changed**
- New durable job kind `pve.server.power/v1` (`internal/durablejobs/store.go`, external, never replayed) and its
  runner `project.ServerPowerRunner` (`internal/platform/project/cloud_server_power_job.go`), wired always on in
  `cmd/api/main.go` (4 workers). `pve.Service.PowerAction` returns the task's UPID instead of waiting for it;
  `pve.Service.FollowPowerTask` waits for the task (and for an HA-managed VM to reach the state, `waitHAPower`) and
  maps a failed task to a tenant-facing fault (`powerTaskFault`). `pveAction` answers `200` at acceptance and queues the
  job with key = the UPID. The job writes a failed task as `data.server.fault.message` on the server row
  (`cloud.Repo.SetServerFault`, by id and only while the row still carries that task's digest, `powerTask`, recorded
  by `cloud.Repo.SetPowerTask` when a power action goes through and replacing the last fault) and refreshes the row
  when the task ends. `pve.FollowPowerTask` logs the provider's raw exit status; the row gets the sanitized fault. `pve.CarryServerFault` keeps the fault over a sync (`ServerSyncProvider.MergeCached`), a sample (`sampledData`)
  and a refresh (`KeepRowIdentity`). `pve.Client.WaitTask` returns a typed `TaskFailedError` for a failed task.

**Why**
- A soft stop or reboot held the HTTP request for up to about 65 seconds until the Proxmox task ended (issue #663,
  item 3 / #1044). Proxmox tells the tenant at acceptance (the UPID exists); the row shows the outcome through the
  existing refresh and sync, and a failure now shows on the row instead of only in the request's answer.

**Diagrams updated:** none; same components, routes and flows as the server create job (#591) — the new job kind is a
behaviour detail of the Project cloud handlers row (`c3-components.md`).

**Not verified:** on a lab. `TestPowerActionReturnsAtAcceptance`, `TestFollowPowerTask`, `TestFollowPowerTaskWaitsForHA`,
`TestCarryServerFault`, `TestServerSyncCarriesPowerFault` and
`TestServerPowerActionAnswersAtAcceptanceAndJobShowsFailure`, `TestServerPowerActionStaleFaultIsIgnored`,
`TestServerPowerActionTaskWriteFailureFallsBackToTheRequest`,
`TestServerPowerActionUnreadableTaskPastLifetimeWritesOutcomeUnknown` run against a fake cluster and a real database.

## 2026-12-21: allow-listed third-party chart moves in a platform BOM upgrade

**What changed:** no component, container or relation. Component "Platform installations": `Classify`'s
third-party rule is the table `thirdPartyMoves` (cluster, component and chart name): cert-manager on the seed and
the platform cluster, and on the platform cluster `cilium`, `cnpg` (`cloudnative-pg`), `kamaji`, `kamaji-etcd` and
`proxmox-csi` (`proxmox-csi-plugin`). Each moves as class `chart` in its wave under the rules of a chart of the
product, with values changed only by one sanctioned per-pair delta (`thirdPartyDeltas`), in a pair with no `seed`
or `machines` row; every other third-party chart is refused. A component marked `feature` of a chart on the
allow-list is added as class `added` (the third-party operator charts' path). The read check is
`TestThirdPartyMoveRenders` / `thirdPartyReads`.

**Why:** the BOM-upgrade step 2 moves the platform's third-party charts (Kamaji, kamaji-etcd, CNPG, proxmox-csi,
Cilium) in their own pin changes; before this change only cert-manager could move, and the plan refused any values
change. Each pin change adds its own allow-list row, read entry and, where needed, delta row.

**Diagrams updated:** none (no deployed component or relation changed)

## 2026-12-12: Functions: plan image changes from a followed tag

**What changed**
- `internal/cloud/function/follow.go` keeps the opt-in tag and pause state outside the immutable deployment snapshot.
  `TagSync` checks the registry and tag before calling an injected digest resolver. Its only proposed change is a
  digest-pinned image. The resolver has a test double only; no scheduler, registry call or opt-in route is enabled.
- The project handler reads the preference from the function record, not from deployment history. Adopting a
  rollback pauses an existing preference in the same transaction as the serving snapshot and billing row.
- The internal handoff to the deployment path checks the selection and serving records again under the function
  lock after taking the quota lock. No registry lookup happens in this transaction. Only tests call the handoff.

**Why**
- A failed read cannot replace a serving image. Comparing the deployed pin before the runtime's platform digest
  avoids repeated proposals for a multi-platform image. Pausing on rollback keeps the tag from undoing that choice.

**Diagrams updated:** none (existing function records and deployment flow; no new component or external call).

## 2026-12-21: Per-project bucket for platform-managed database backups

**What changed**
- The platform-managed backup store on the internal RustFS no longer uses one shared `cnpg-backups` bucket with
  `projects/<projectId>/` prefixes. Each project gets its own versioned bucket `<bucket>-<projectId>`
  (`client.BackupProjectBucket`), created by the portal with the project's limited IAM user
  (`client.EnsureProjectBackupUser`), whose canned policy (`client.ProjectBackupPolicy`) allows only the own bucket
  (no `s3:prefix` condition on `s3:ListBucket`) and denies bucket create/delete and bucket-configuration writes
  everywhere. `dbaas.BackupConfig.BucketFor` / `PrefixFor` and the chart values put the backup and restore paths in
  the project's bucket; operator-configured backup stores are unchanged.
- The object-store platform run no longer creates a shared bucket: `internal/platformlife/objectstore_run.go`
  checks the internal store's admin frontend with the root credential (`client.CheckRustFS`, recorded as
  `storeBootstrapDone`) and the `object-store-admin` Check row says what it proves.

**Why**
- On the v0.16.0-rc.1 lab drill no managed PostgreSQL database could back up: barman calls `HeadBucket` first,
  RustFS 1.0.7 authorizes it as `s3:ListBucket` with the request's query values, and a `HeadBucket` has no `prefix`,
  so the prefix-conditioned Allow on the shared bucket refused every request with 403. One bucket per project
  needs no prefix condition and isolates projects by bucket. No external system, container, credential store or
  route changes; the same RustFS store, admin port and egress fence serve it.

**Diagrams updated:** docs/architecture/c4/c3-components.md (DBaaS row: backup users scoped to the project's own
bucket). No container or sequence change.

## 2026-12-19: the platform BOM pins sandbox chart 0.2.6 (#857, no new element)

**What changed:** no component, container, route or relation. `deploy/platform/platform-bom.yaml` pins
`proxcloud-sandbox` 0.2.6 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4, 0.2.5) by the digest its tag published.

**Why:** 0.2.6 changes only the warming deny-all policy, whose empty rule lists Cilium rejected; a chart reaches a
platform only through the BOM that pins it.

**Diagrams updated:** `c2-containers.md`: the chart label names 0.2.6, and the row of `proxcloud-sandbox` says 0.2.5 is
pinned by the BOMs of 0.15.0-rc.2 to 0.15.3 and 0.2.6 by the BOM of `main`.

## 2026-12-19: Root SSH login for a server created with username root

**What changed**
- Tenant VMs: a server created with password login user `root` now accepts root's password over SSH (an sshd drop-in
  `PermitRootLogin yes`, written and reloaded by a platform vendor-data script part, plus `disable_root: false`). The
  create form warns about the brute-force exposure. No new component, route or credential store.

**Why**
- OpenSSH's `PermitRootLogin prohibit-password` default and cloud-init's `disable_root` forced command refused a create
  that reported success (#969). The owner chose to allow root login with a clear warning.

**Diagrams updated:** none (no container, component or relation changed).

## 2026-12-19: Platform lifecycle: optional stateful components rule

**What changed**
- `internal/platformlife` completes the A11 lifecycle rule: `BOM.For` selects optional components from the
  installation settings (`Spec.enabledFeatures`: shared sandbox, an enabled object store block with the services
  gateway); the `deleteData` approval on an installation save and on a run lets an operator turn an enabled store
  block off and delete the store Applications, volumes and records (never enabling or managing a store); the
  `capacity` row counts selected optional stateful components on the `system` group.
- No deployed component, trust boundary or flow of the shipped platform changed: the shipped BOM still declares
  no store component and no store is provisioned.

**Why**
- A stateful feature that holds tenant data must not be dropped silently by a save, an apply or a Remove; the
  operator confirms "delete the data" after a backup of their own, and the capacity row warns before pods land on
  a system machine.

**Diagrams updated:** none (no deployed component or relation changed)

## 2026-12-19: Customer MCP S3 access key tool

**What changed**
- The customer toolset adds `create_s3_key`, which dispatches through the existing `POST /api/v1/project/{id}/s3-keys`
  route (same `project:cloud_resource:api_access` gate, suspension check, name validation and audit). No new
  endpoint, service, data store or provider connection is introduced.
- `LIST_BACKUPS` on a server of a Proxmox provider without `config.backupStorage` answers an empty list, matching a
  managed database without a backup object store; the other backup actions keep their refusal.

**Why**
- A customer can create an app-scoped S3 access key without handing the agent the project's own credentials, and
  reads no error where there are no backups to list.

**Diagrams updated:** none (the in-process MCP to project REST path is unchanged).

## 2026-12-19: Patched CAPMOX image (`capmox.yml`, `images.capmox`)

**What changed**
- New container in C2c "Build and delivery": `capmox.yml`, a hosted-only workflow that builds `proxcloud-capmox`
  (`deploy/capmox`) from the upstream source of cluster-api-provider-proxmox v0.9.2 with the two commits of upstream
  pull request 978 (go-proxmox v0.12.0), scans it with the Trivy gate, pushes it once per `proxcloud-capmox-v*` tag
  to `ghcr.io/mutex-solutions/proxcloud-capmox` and signs it with its own build-provenance attestation.
- The platform BOM names that image (`images.capmox`). The provider manifest inside `proxcloud-clusterctl` is
  rewritten to it at build time, and a platform run sets it on the Deployment `capmox-system/capmox-controller-manager`
  of the seed (stage 7) and of the platform cluster (stage 9): `internal/platformlife/capmox.go`, with one new call
  of the Kubernetes client (`SetContainerImage`). No new credential and no new network path: the run uses the seed
  and platform cluster access it already has, and both clusters pull the image from GHCR as they pull the others.

**Why**
- The upstream v0.9.2 image links go-proxmox v0.8.2, which does not read the answer pve-manager 9.2.30 and later give
  for a held VM ID, so the provider never deletes a machine there and every roll stalls. No upstream release carries
  the fix yet, and this product does not change the provider version of an installed platform, so the same version
  is built here with the fixed client.

**Diagrams updated:** c2-containers.md (C2c)

## 2026-12-14: Platform lifecycle: compare first bindings for both stores

**What changed**
- `platformlife.boundStorePair` checks projected claims and volumes against separate PVC, CSI and PV
  creation results. It shares identity and retained-state checks with the Pending comparison, but requires
  a changed claim resource version, a Bound phase on both sides and the expected disk and topology.

**Why**
- Partial observations and reused volumes must not be mistaken for a first binding. A match cannot prove
  who supplied the records or which consumer has the disk. Both still require independent confirmation.

**Diagrams updated:** none (no new cluster calls, writer, provisioner or consumer).

## 2026-12-14: Platform lifecycle: compare pending store claims

**What changed**
- `platformlife.pendingStorePair` compares projected Kubernetes inventory with two independent creation
  acknowledgements from one operation. The tenant and internal roles come from the validated BOM.

**Why**
- A name alone cannot distinguish a new claim from a replacement. The check requires the original UID and
  resource version, the expected claim settings and no conflicting volume. It neither establishes ownership
  nor allows a caller to retry a creation or attach a disk.

**Diagrams updated:** none (local comparison only; no runtime caller or new cluster operation).

## 2026-12-14: Object store volume inventory signals

**What changed**
- The existing Kubernetes volume reader keeps a canonical claim operation UUID and the supported filesystem
  and reclaim policy for comparison. It records incompatible options as flags instead of copying their contents.

**Why**
- Dropping a selector, data source, owner or read-only flag could make a claim look like an ordinary new one.
  Inventory can be compared with separate receipts, but never proves ownership on its own.

**Diagrams updated:** none (same bounded reads, no new client, route or write).

## 2026-12-14: Capacity of a proposed object storage pair

**What changed**
- `platformlife.checkStoreCapacity` evaluates supplied storage definitions and per-node measurements for
  the system group. It distinguishes a shortage from missing or inconsistent observations and refuses
  recorded stores, which need a separate growth and ownership check.

**Why**
- Both data claims can land on one node. Summing the available space of two local stores, or two views of
  the same shared pool, can admit a pair that does not fit.

**Diagrams updated:** none (pure calculation, no live reader or change to the installation flow).

## 2026-12-14: Platform lifecycle: S3 gateway chart inputs

**What changed**
- `platformlife.storeGatewayValues` builds an internal preview from the validated gateway and store roles,
  installation settings, site domain and a digest-pinned image. It returns the gateway namespace separately.
  The chart still supplies the disabled default and request limits.

**Why**
- The tenant backend cannot be inferred from the gateway namespace. A preview must not select a store by list
  order or reuse the address of a service whose previous assignment is still recorded.

**Diagrams updated:** none (no runtime caller, new infrastructure or change to the installation flow).

## 2026-12-14: Platform lifecycle: S3 gateway declarations

**What changed**
- `platformlife.BOM.Validate` checks the identity, placement, pin and wave of the optional services gateway.
  The S3 route takes both store namespaces from their named components, not from static gateway values.
- `BOM.For` leaves the gateway out while no service selects it. No chart is pinned or installed by this change.

**Why**
- The internal store may appear first in the BOM. A gateway cannot infer its tenant backend from list order or
  its own namespace, and an installation without the stores must not acquire a gateway by default.

**Diagrams updated:** none (declaration checks only, no runtime integration or new external call).

## 2026-12-12: optional managed-services gateway chart for S3

**What changed**
- New `deploy/charts/proxcloud-services-gateway` chart: two HAProxy replicas on the system group terminate TLS from
  an existing Secret on one MetalLB address. One tenant hostname leads only to the `objectstore` API in the tenant
  store's namespace. The gateway and both stores must occupy three distinct namespaces.
  There is no route to the internal store, console or admin API. The chart is off and outside the BOM; the HAProxy
  image is pinned by digest and the chart publishes from the tag `proxcloud-services-gateway-v*`.

**Why**
- Keep the path-style S3 endpoint and its request limits separate from private management and backup traffic, without
  changing the signed host or request target.

**Diagrams updated:** `c2-containers.md` (C2d, container table and trust boundaries).

## 2026-12-12: Platform lifecycle: optional stateful object storage declarations

**What changed**
- `platformlife.BOM.Validate` accepts `objectstore` as one feature with two workload Applications, `objectstore`
  and `objectstore-internal`. Both require the same mirrored RustFS chart pin, distinct namespaces, group `system`
  and `stateful: true`. The Argo CD renderer keeps pruning off for stateful Applications.
- `BOM.For` selects components per feature. Shared sandboxes still select only `sandbox`. No installation setting
  enables the stores, and the shipped BOM and upgrade rules are unchanged.

**Why**
- Tenant objects and platform backups need separate stores. The platform records volume ownership by namespace.
  A single feature keeps the pair together without making either an implicit part of a sandbox installation.

**Diagrams updated:** none (no deployed component or relation changed)

## 2026-12-12: Customer MCP bucket inventory

**What changed**
- The customer toolset adds `list_buckets`. It dispatches through the existing project resource list with a
  fixed `BUCKET` filter and page size. No new service, data store or provider connection is introduced.
- `create_bucket` and `delete_bucket` reuse the project's cloud write routes, including their permission and
  ownership checks. Both fix the resource type to `BUCKET`; neither offers an empty or force option.

**Why**
- Customers can page through bucket metadata without giving the agent a storage key or access to object contents.

**Diagrams updated:** none (the existing in-process MCP to REST path is unchanged).

## 2026-12-11: PR #899 VM catalog producer (`vm-catalog.yml`)

**What changed**
- New container in C2c "Build and delivery": `vm-catalog.yml`, a hosted-only workflow that rebuilds the VM catalog
  from `images/vm_catalog/` on `main` and from registry reads it verifies itself (each image's own attestation by
  `vm-artifact-export.yml`, its contract files, its tag), pushes it to `ghcr.io/mutex-solutions/proxcloud-vm-catalog`
  (`v1-<serial>`, `v1-<serial>-bundle`, pointer `v1`) and signs it with its own build-provenance attestation.
- `vm-artifact-export.yml` gained the hosted job `catalog-refresh`: after `verify` succeeded it dispatches
  `vm-catalog.yml` with no data. The four existing jobs are unchanged.

**Why**
- A new image of a family the portal already supports should reach sites without a portal release. The signer is a
  workflow file of its own because a Sigstore certificate names the file, not the job, and the export workflow's
  `attest` job also signs a digest the self-hosted export job reports: portals trust `vm-catalog.yml` only.

**Diagrams updated:** c2-containers.md (C2c)

## 2026-12-07: PR #779 functions: outbound rules per function

**What changed**
- Functions, cluster side: the function's egress policy is rendered from its outbound rules (`Snapshot.Network`,
  the sandbox `Network` type). `SiteWideEgressPresent` reads the site-wide allow `function-tenant-egress-internet`
  by name: absent on a 404 alone (the client's get no longer takes a 2xx without an object for absent), present
  only when the answer is that policy; `GetClusterScoped` joins the cluster surface for that read alone.
- Functions, portal side: `network` on a function, part of its deployment, compared in one normal form
  (`sandbox.Network.Same`: masked prefixes, lower-case names, sorted without repeats, resolvers only where an
  allow list names a domain). Rules
  that keep anything out are taken only where the policy can be written, and never applied without it; an allow
  list also only after a 404 read of the site-wide allow (a deny holds over that allow); a rollback that widens
  them answers a `warning`; a change of them is audited as `SET_NETWORK`.
- Functions, portal side: the two writers of a function's policy no longer cross. The deploy sync reads the function
  again and writes under its record's lock, which a deployment's claim waits for; a deployment whose rules differ
  from the ones of the policy on record is applied only with that policy written (a 403 fails it, the function
  keeps what it had); an apply that failed after its policy write records that policy, so the way back writes the
  serving rules over it before the claim goes; the claim of a deployment also holds the deployment that served when
  its request read the function.
- No new container or relation.

**Why**
- Egress rules per function, after v0.15.0 (allow lists not offered until sandbox chart 0.3.0): a restriction is
  accepted only where the site can enforce it, and a rollback cannot bring back wider rules without saying so.

**Diagrams updated:** none (c3-components.md rows only)

## 2026-12-03: a server create answers 202 and builds in a durable job (#591)

**What changed:** a new durable job kind `pve.server.create/v1` (`internal/durablejobs/store.go`, external, in
`ClaimDeadKinds` for its dead-job pass, never replayed) and its runner `project.ServerJobRunner`
(`internal/platform/project/ cloud_server_job_pve.go`), started by `cmd/api/main.go` always, 8 builds at a time per
process, lease renewed every third of `PROXCLOUD_JOBS_LEASE_DURATION`. `POST /project/{id}/cloud` type `SERVER` on
Proxmox splits in two: `pvePlanServer` (checks, placement, quota reservation, password hashed) in the request, which
writes the row in `BUILD` (external id = a build name), the job and its record (collection `pveServerBuild`) in one
transaction and answers `202`; `pveRunPlan` (`pve.Service.CreateServer`) in the job. `CreateServerReq` takes the run's
`BuildName` and a `Cloned` hook that records the vmid; `pve.Service.RemoveBuild` and `ResumedServer` let the next run
remove or take what a stopped run left. At the end the row moves to the vmid (`cloud.Repo.ChangeExternalID`), or shows
`ERROR` with a fault; the reservation and the record go. Before each clone the job resolves the image again and clones
only if it names the same vmid and node and that VM is a template (`pveCloneSourceErr`); otherwise the create fails
(`image_gone`). The request sets the reservation to last as long as the row may stay pending (`pve.PendingRowKeep`). A
job that died without ending its create is ended by the runner's dead-job pass (`ServerJobRunner.CleanupDead`, under
`durablejobs.Store.ClaimDead`, last result `cleaned_up`); a project gone fails the create at once.
`cloud.CloudResource.PendingCreate` marks such a row: the server sync keeps it (`KeepUnread`, 24 hours) and its
inventory proof and observation pass over it, the quota and billing skip it, writes on it answer `409` (a failed one may
be deleted). The idempotency record keeps the job's id and a failed build frees the key, in the transaction that writes
the row's `ERROR` by its id (`cloud.Repo.SetPendingData`). The job carries every step of a create in the request: the
egress record and filter, `StillWanted`, the member sets. The create's audit event is written when the job ends
(`SUCCESS` under the vmid, `FAILURE` with the reason). A run holds its lease (`withLease`): each renewal bounded by a
third of it, the build cancelled two thirds of a lease after the last renewal that held or at a lost lease, and what it
allocated given back with a context that is not cancelled. At a stop `cmd/api` cancels the runner and waits, within the
shutdown grace, for its builds to undo what they made (`Run` joins its workers); a seed write is not cancelled.
`ResumedServer` answers `ErrBuildBusy` for a vmid on a node that is down (the job defers) and starts a server only if
`StillWanted` passes. `pvePlanServer` counts the provider's queued creates on their node (`pveQueuedServers`). A row in
`BUILD` named as `serverId` answers `409` (`pveServerRef`). The shutdown grace stays 16 minutes: a rebuild, an image
made from a server and a load balancer create still run inside their request. The console's server list and page refresh
every 5 s while a server builds and show a failed create's reason. Load balancer appliances still build inside their
request (`pveBuildServer`).

**Why:** a server create was one HTTP request of up to 15 minutes, so proxies, browsers and rollouts all waited for it
(rollouts up to 16 minutes per pod).

**Diagrams:** `c4-code.md` sequence (a); `c3-components.md`: the Project cloud handlers row.

**Not verified:** on a lab. `TestServerCreateJobResumesAfterTheProcessStops`, `TestServerCreateJobFailures` and
`TestServerCreateJobLeaseAndStop` run the job against a fake cluster.

## 2026-12-16: PR #995 VM catalog operator approval

**What changed**
- The template-update component gained the operator approval of signed-catalog entries
  (`internal/templateupdates/catalog_decisions.go`, `catalog_action.go`, `catalog_recovery.go`): two
  new tables, `templateCatalogEntry` (the decision per package) and its insert-only history, plus the
  local revocation list `templateCatalogRevoked` written by the audited serial reset. The states
  (`builtin`, `new`, `approved`, `changed`, `rejected`, `unsupported`, `gone`) derive from the current
  verified catalog against the stored decision; the trust hash covers the trust fields only.
- New admin routes under `/admin/template-updates/catalog` (`admin:service:manage`, audited):
  approve / reject / reset of one entry and the serial reset. Discovery offers approved entries;
  importing an unapproved catalog-only package answers 409 `catalog_entry_not_approved`; Publish of
  an image whose entry is `preview` needs `acknowledgePreview` (409 `preview_not_acknowledged`).

**Why**
- v0.15.2 shipped the catalog read-only; a new image of a known family should become importable only
  after an explicit operator decision bound to the entry's trust facts (package, slug, family,
  variant, os-release, default user, rolling, minimum resources), with the preview acknowledgement
  where tenants start to see a template (Publish), and with a recovery path for a catalog accepted
  with a too-high serial.

**Diagrams updated:** none; the approval is an API-container component over the existing PostgreSQL
edge (c2-containers.md, c3-components.md unchanged). No new external system or trust boundary: the
same `admin:service:manage` gate as the other Template updates mutations.

## 2026-12-15: PR #974 VM catalog reader (read-only)

**What changed**
- The API container gained the signed-catalog reader (`internal/templateupdates/catalog_*.go`): an anonymous
  GHCR fetcher, a sigstore-go verifier on the embedded public-good trusted root (new dependency
  `github.com/sigstore/sigstore-go`, with its transitive tree), the serial policy and a state store.
- One new table `templateCatalog` (the high-water mark and the last accepted bytes), created at startup like
  the other template-update tables. No other table.
- New egress host `tuf-repo-cdn.sigstore.dev` (daily trusted-root refresh in `follow`/`pinned`); `ghcr.io`
  was already contacted for the images. Blob redirects stay on `pkg-containers.githubusercontent.com`.
- New admin route `GET /admin/template-updates/catalog` (`admin:service:read`) and a read-only panel on
  **System → Template updates**.

**Why**
- A new image of a family the portal already supports should reach sites without a portal release, with the
  trust bound to the `vm-catalog.yml` workflow on `main` and not to tags or the registry. v0.15.2 reads it
  read-only: it selects the offered digests of the built-in lines; the approval flow of a later release
  decides what a catalog-only entry may import.

**Diagrams updated:** none; the reader is an API-container component over the existing PostgreSQL and
GitHub Packages edges (c2-containers.md, c3-components.md unchanged).

## 2026-12-12: PR #926 Backport user deletion and Admin API routing to the 0.15 line

**What changed**
- The operator console and Admin API remove a deleted user's organization and project memberships through the shared membership write (#901).
- For an unknown route, the authenticator now uses the mounted router's not-found response, including the Admin API's `NOT_FOUND` response (#905).

**Why**
- A deleted account must not leave roles behind. Clients also need a consistent error format for each API.

**Diagrams updated:** `c3-components.md` (Authenticator and Organization). No new service or trust boundary.

## 2026-12-11: the platform BOM pins sandbox chart 0.2.5 (#878, no new element)

**What changed:** no component, container, route or relation. `deploy/platform/platform-bom.yaml` pins
`proxcloud-sandbox` 0.2.5 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4) by the digest its tag published.

**Why:** the sandbox-proxy and runtime built with Go 1.27.5 and `golang.org/x/net` v0.64.0 are in the chart, and a
chart reaches a platform only through the BOM that pins it.

**Diagrams updated:** `c2-containers.md`: the chart label names 0.2.5, and the row of `proxcloud-sandbox` says 0.2.4 is
pinned by the BOM of 0.15.0-rc.1 and 0.2.5 by the BOM of `main`.

## 2026-12-11: sandbox chart 0.2.5 pins Go 1.27.5 builds of the proxy and the runtime (no new relation)

**What changed**
- Helm chart `proxcloud-sandbox` 0.2.5: `images.proxy` and `images.runtime` are the builds of `main` `a87bff35`, built
  with Go 1.27.5 and `golang.org/x/net` v0.64.0. No container or relation is added or removed; published from
  its tag and pinned by the platform BOM.

**Why**
- 0.2.4 pins a proxy and a runtime built with Go 1.27.4 and x/net v0.63.0, which lack the fixes of GO-2026-7051 and
  GO-2026-7052; a release tag's images are not the ones the chart runs.

**Diagrams updated:** c2-containers.md (the row "Helm chart `proxcloud-sandbox`").

## 2026-12-10: the platform BOM pins sandbox chart 0.2.4 and tenant cluster chart 0.1.21 (#848, no new element)

**What changed:** no component, container, route or relation. `deploy/platform/platform-bom.yaml` pins
`proxcloud-sandbox` 0.2.4 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3) and `tenantCharts.kubernetes`
`proxmox-kamaji-cluster` 0.1.21, each by the digest its tag published.

**Why:** the runtime that kills a timed-out exec (#665) and the Gateway API carrier sync (#824) are in the charts, and
a chart reaches a platform only through the BOM that pins it.

**Diagrams updated:** `c2-containers.md`: the chart label names 0.2.4, and the rows of `proxcloud-sandbox` and
`proxmox-kamaji-cluster` say 0.2.4 and 0.1.21 are pinned by the BOM of `main`.

## 2026-12-10: sandbox chart 0.2.4 pins a newer sandbox runtime (no new relation)

**What changed**
- Helm chart `proxcloud-sandbox` 0.2.4: `images.runtime` is the build of `main` `e039f984`, whose `sandbox-init` kills
  a command at its exec timeout (#674). It carries 0.2.3's Role for the prepull pods in mode shared. No container or
  relation is added or removed; published from `main` on 2026-12-10 and pinned by the platform BOM (chore-platform-bom-sandbox-024).

**Why**
- Chart-managed sandbox nodes got the runtime of `d26edd2e` from every chart up to 0.2.3, so a timed-out command went
  on running there (#665).

**Diagrams updated:** c2-containers.md (the row "Helm chart `proxcloud-sandbox`").

## 2026-12-07: PR #789 sign in with Google on the portal's own page

**What changed**
- Client SPA (C4 code, sequence d): the sign-in page lists the providers of the public `GET /api/v1/auth/providers`
  and sends `kc_idp_hint` with an alias of that answer only; the page that asked for the sign-in travels in the OIDC
  state and is restored by the router only as a path of the console (`lib/signin.ts`).

**Why**
- v0.15.0 item P3 of the sign-in design: a person who uses Google signs in from the portal's page without a Keycloak
  page, an invitation link survives the sign-in, and neither a URL alias nor a return path can send the browser
  elsewhere.

**Diagrams updated:** c4-code.md (sequence d, the paragraph on providers for everybody)

## 2026-12-07: PR #787 organization providers on the product's first-login flow

**What changed**
- Per-org SSO (component, C3): an organization's Keycloak instance names `proxcloud first login` when the realm has
  it, on save and moved by the reconcile loop, else Keycloak's stock flow; never moved back, also
  when the flows cannot be read.
- Trust boundary "Tenant IdP to customer realm" in C2 and the SSO login sequence in C4: the flow an organization's
  first sign-in goes through.

**Why**
- v0.15.0 item P5 of the sign-in design (rule M7 point 7, finding F1 of its security review): the stock flow links an
  existing account by a mail link once the realm has a mail server and shows a profile page.

**Diagrams updated:** c2-containers.md (trust boundaries table), c3-components.md (Per-org SSO row), c4-code.md (SSO
login sequence)

## 2026-12-07: PR #769 sandbox-proxy gets a public mode for function hosts (no new element)

**What changed**
- Sandbox proxy (`internal/sandboxproxy/fn_public.go`, `fn.go`, `cmd/sandbox-proxy/main.go`): behaviour change.
  With `FUNCTION_PUBLIC_DOMAIN` the same binary is the public proxy: it serves only functions whose Deployment
  carries the public mark, under the public zone, and checks the host, the mark, the caller token and the rate limit
  before it wakes or reports anything, with a bearer of its own. A body cap, a bound on the start of an answer, an
  idle bound and a connection cap per replica; a served request ends within about 5 s of the mark going. A setting
  of the private proxy, or no certificate or token, ends the process at start.
- No container, component or relation is added: the public Deployment comes with the sandbox chart later.

**Why**
- Groundwork for public function endpoints, not offered in v0.15.0: they need an internet-facing proxy that cannot start
  as the private one, refuses before it costs anything, and holds no path to a private function.

**Diagrams updated:** none (c3-components.md, row "Sandbox proxy").

## 2026-12-07: PR #774 an operator check asks the API's own public URL whether /mcp is usable (no new element)

**What changed**
- proxcloud-api (`internal/platform/admin/mcpreach.go`): new behaviour. `GET /api/v1/admin/mcp/reach` sends requests
  from the API to its own public URL (`PROXCLOUD_SELF_API_BASE_URL`), through the edge: the resource metadata, the
  identity provider's metadata URLs it names, `POST /mcp` without a credential and a `subscriptions/listen` stream
  opened with the caller's own bearer token, which goes only to that URL. Row `/mcp` of c2-containers.md.
- No container, component or relation is added or removed.

**Why**
- A slow MCP connect came from a hop in front of the API (a silent identity provider, a buffering proxy), which the
  operator could only find with curl from outside.

**Diagrams updated:** none (c2-containers.md, API surfaces, row `/mcp`).

## 2026-12-07: PR #775 the API pins the safety fields of the realm's providers for everybody

**What changed**
- Per-org SSO (component, C3): `platform.go` pins the flows, sync mode, Trust Email, essential claim, login hint,
  link-only and stored tokens of the customer realm's Google, Microsoft and GitHub instances in the reconcile loop,
  audited; turns Microsoft and GitHub off while the realm verifies addresses by mail; the guard refuses such an
  instance whose Trust Email or sync mode differs; the sweep also removes empty accounts these providers made in an
  enforcing organization's domain.
- API routes (C2): `GET /api/v1/auth/providers` (public, the portal's sign-in buttons) and
  `GET /api/v1/admin/sso/platform` (operator, read only).
- Trust boundary "Operator's realm-level IdP to customer realm" in C2: the pinned fields replace the operator's hand.

**Why**
- v0.15.0 item P2b of the sign-in design (rules M2, M4, M7 point 8, M9.1, M13 and finding F3 of its security review):
  a provider for everybody must never vouch for an address it does not check, rewrite an address, or join an existing
  account without a sign-in to it, whatever was set by hand in Keycloak.

**Diagrams updated:** c2-containers.md (routes table, trust boundaries table), c3-components.md (Per-org SSO row)

## 2026-12-07: PR #776 a public MCP client in the customer realm, one authorization server in the MCP metadata

**What changed**
- Keycloak (container): the realm import (chart Job, Compose `keycloak-config`, the development `docker-compose.yml`)
  creates the public client `proxcloud-mcp` in the customer realm on every install: PKCE S256 required, the standard
  flow only (no password grant, no implicit flow, no service account), redirect URIs `http://127.0.0.1/*` and
  `http://localhost/*` only. The operator realm gets none.
- proxcloud-api (container), route `/mcp`: the RFC 9728 metadata names one authorization server, the customer realm.
  The operator realm is no longer listed beside it.

**Why**
- v0.15.0 item L4 of the MCP start-up study: the OAuth sign-in of an MCP client ended before the browser (3.1 s,
  dynamic registration refused by the realm's default policies), and a client offered two realms took the first, so an
  operator's sign-in landed in the customer realm. Operators use an Admin API key: the admin routes take no token of an
  MCP client.

**Diagrams updated:** c2-containers.md (route table row `/mcp`, Keycloak row)

## 2026-12-07: PR #773 a node group edit reads the cluster's MachineDeployments for its quota (refs #721)

**What changed:** no container or component. The quota of a node group edit (`kamajiEnforceQuota`,
`internal/platform/project/cloud_kamaji_create.go`) lists the cluster's MachineDeployments on the management cluster
(`kamaji.Service.MachineDeployments`, `internal/cloud/kamaji/service.go`) when the project has a limit: one more read on
the existing relation of the API to the management cluster, under the `get` and `list` rule the account already has. No
new write and no new right. The row Managed K8s create on Proxmox ([c3-components.md](c3-components.md)) says so.

**Why:** the server rows of a cluster's workers do not say which node group a worker is of, nor whether it is leaving.
The workers of a removed group whose MachineDeployment the portal could not delete stood in for workers of the cluster,
and an edit could take the project over its limit. Their object says both: it stands, or it is being deleted or gone.

**Files:** `internal/cloud/kamaji/service.go`, `internal/platform/project/cloud_kamaji_create.go`,
`internal/platform/project/cloud_kamaji.go`, `test/integration/kamaji_node_groups_test.go`, `docs/managed-k8s.md`,
`docs/api.md`.

## 2026-12-07: PR #770 functions: an egress policy of each function's own

**What changed**
- Functions, cluster side: `Apply` writes the CiliumNetworkPolicy `<id>-egress` before the Deployment when asked,
  owned by it after; `ApplyEgress` for a function that has its Deployment; `Delete` removes one without an owner.
  `sandbox.BuildEgressPolicy` takes the selector label and the owner; a sandbox's policy is unchanged.
- Functions, portal side: new `cloud_function_egress.go`; the record holds `egressPolicyAt`; the deploy sync writes
  the policies of older functions. A 403 from the cluster means no policies there, remembered a minute per provider.
- No new container or relation.

**Why**
- Groundwork for egress rules per function, not offered in v0.15.0: every function needs a policy of its own before the
  site-wide allow can go, and the portal must keep working on clusters whose function role cannot write one yet.

**Diagrams updated:** none (c3-components.md rows only)

## 2026-12-07: PR #771 list and revoke pending organization invitations

**What changed**
- Organization (component): `GET /organizations/{id}/invites` lists the pending invitations and `DELETE
  /organizations/{id}/invites/{inviteId}` revokes one, for holders of `organization:manage_members`; revoking takes
  what removing a member with the invitation's role takes. A revoked token admits nobody.

**Why**
- v0.15.0 item T5 of the tenancy plan (gap 9, decision TD4): an organization had no way to see or take back an
  invitation it sent, and the console invited to every project.

**Diagrams updated:** c3-components.md (Organization row)

## 2026-12-07: PR #768 the customer realm's sign-in flows in the realm job

**What changed**
- Keycloak (container): with per-org SSO the realm import (chart Job, Compose `keycloak-config`, the development
  `docker-compose.yml`) adds the flows `proxcloud first login` and `proxcloud post login`, keeps the address fixed
  (username editing off, Update Email disabled), makes names optional, takes `manage-account-links` out of
  `manage-account`, and never deletes a flow (`IMPORT_MANAGED_AUTHENTICATION_FLOW=no-delete`). The
  `proxcloud-idp-admin` service account also reads the realm (`view-realm`).
- Trust boundary "Operator's realm-level IdP to customer realm" in C2: the flows offered to such a provider, the
  address its holder cannot change.

**Why**
- v0.15.0 item P2a of the sign-in design (rules M3, M9.2, M10.5 and M12, findings F1, F5 and F11 of its security
  review): a provider for everybody must never join an existing account without a sign-in to it, must not skip the
  account's one-time code, and the address, now the lookup key, must stay fixed. The realm gets no mail server, so
  Keycloak's mail link stays off.

**Diagrams updated:** c2-containers.md (Keycloak row, trust boundaries table)

## 2026-12-07: a failed sandbox start is deleted in up to three tries and not billed by its cleanup (#765, refs #721, no new element)

**What changed:** no container, component or relation.

- `cleanupFailedStartup` (`internal/platform/project/e2b_startup.go`): the delete of a sandbox whose create, resume
  or fork failed is tried up to three times, 1 s and then 2 s apart, each try at most 10 s, within the 30 s it had.
- `sandboxDeleteAt` is `sandboxEnd(..., read)` (`internal/platform/project/cloud_sandbox.go`): the cleanup ends the
  row without reading the sandbox first, so a pod that turned Ready after the start gave up does not make the row
  billable. Its `latestEnd`, which no caller set, is gone. A delete by the customer reads first, as before.
- `sandboxCreate`: a `StartupError` answers 503 with its phase, also for the sandbox that went while it started (404
  before), as `e2bCreate` does.
- `startupProgress` (`internal/cloud/sandbox/startup.go`): `CrashLoopBackOff` is a terminal runtime reason; no reason
  points at the sandbox's logs.
- Tests: `TestFailedStartDeleteIsTriedAgain`, `TestBothCreatesAnswerOneWayWhenTheSandboxGoesWhileItStarts`,
  `TestFailedCreateIsNotBilledWhenItsPodTurnsReadyAtTheCleanup` (`test/integration/sandbox_failed_start_test.go`),
  `TestStartupProgressReasons`, `TestStartupReasonsDoNotPointAtLogs`.

**Why:** the review of #683, collected in #721: one delete try left a sandbox behind on a short loss of the cluster,
the cleanup's own read could bill a failed create one minute, the two creates answered the same event with 404 and
503, and the reasons pointed at logs of a sandbox already deleted.

**Diagrams updated:** none; the text of "Cold project-built template create readiness" in `c4-code.md` and of
"Startup, cancellation and retention" in `sandbox-api-port.md`.

## 2026-12-07: PR #751 a load balancer's appliance takes no DHCP (no new element)

**What changed**
- VM firewall (C4.2, `internal/cloud/pve/firewallsvc.go`, `SecureVM`): behaviour change. A VM with a tag
  `pc-lb-<id>` gets the options `applianceFirewallOptions` (`dhcp=0`) and no `0.0.0.0` in its ip filter sets; every
  other VM keeps `vmFirewallOptions` (`dhcp=1`). Rows `vmFirewallOptions` and the address paragraph of c4-code.md.
- No container, component or relation is added or removed.

**Why**
- Both NICs of an appliance have fixed addresses (a tenant network with DHCP is refused for a load balancer), so the
  DHCP option of the VM firewall had no use on it.

**Diagrams updated:** none (c4-code.md, C4.2 table and address paragraph).

## 2026-12-06: PR #736 the account reads its sign-in methods from Keycloak (new relation)

**What changed**
- Account (`internal/platform/account/signin_methods.go`): new route `GET /account/sign-in-methods` that answers the
  account's identity-provider links, read through the Keycloak Admin API client (`FederatedIdentities`, the
  `federated-identity` call the foreign-user sweep already made). The links last seen are kept per account in the new
  table `accountSignInMethods`; a link not seen before is answered with its attach time and audited once
  (`SIGN_IN_METHOD`), the audit line in the same transaction as the row. `POST /user` runs the same read at sign-in.
- New relation: Account to the Keycloak Admin API client ("provider links"). No container is added or removed.

**Why**
- Keycloak's "Linked accounts" page leaves the account console, so the console is where a person sees their methods
  and is told when one is attached.

**Diagrams updated:** c3-components.md (the edge in the component diagram and the row "Account").

## 2026-12-06: PR #744 the API answers 404 for a path no route serves, without a credential too (no new element)

**What changed**
- Authenticator (`pkg/auth/auth.go`, `Enforce`): behaviour change. Without a valid credential, a path the API router
  has no route for under any method answers the router's `404` envelope instead of `401`. `Enforce` reads the route
  table of the chi router it runs in (`routed`) and runs no handler for such a path. A path a route serves still
  answers `401`. Row Authenticator of c3-components.md.
- No container, component or relation is added or removed.

**Why**
- An MCP client that probes discovery paths on the API host (`/.well-known/oauth-authorization-server`,
  `/register`) read the `401` as a sign-in request or a failure; with a credential the same paths answered `404`.

**Diagrams updated:** none (c3-components.md, row Authenticator).

## 2026-12-06: PR #738 one lock per cluster for the changes of its Application (refs #721)

**What changed:** no container or component. `kamaji.Service` gets a field `AppLock` (`lock.ShedLock.Hold`, wired in
`cmd/api` through `project.KamajiFactory`; nil in tools and tests: no lock). `PatchClusterApp`, the one path of every
change of a cluster's Application, takes the lock `k8s-app-<provider id>-<cluster id>` before it reads the
Application and releases it after the write; `pruneMachineDeployments` takes it before it lists the
MachineDeployments and releases it after the deletes. `HoldApp` takes the same lock for an action that writes before
its change of the Application: the operator's load balancer controller enable and switch to the CSI gateway hold it
from their start, before the credential, the Secrets and the disk rows they write, and their own `PatchClusterApp`
takes it no second time. A change waits 30 s and then answers 409; the later pass
(`pruneReplaced`, run by the services sync and the read of a project's clusters) does not wait. The relation of the API
to PostgreSQL gains one more lock row per cluster in `shedLock`. The row of Managed Kubernetes
([c3-components.md](c3-components.md)) says so.

**Why:** each change read the Application and wrote all of it back with no check, and only node group edits and
upgrades waited for each other (the placement lock): two changes that crossed lost one of them, and the later pass
could delete a MachineDeployment that an edit put back between its read and its delete.

**Files:** `internal/cloud/kamaji/service.go`, `internal/platform/project/cloud_kamaji_create.go`,
`internal/platform/project/cloud_lb_cluster_pve.go`, `internal/platform/project/cloud_kamaji_csimigrate.go`,
`cmd/api/main.go`, `docs/managed-k8s.md`, `docs/api.md`.

## 2026-12-06: PR #731 an invitation binds to the proven address that accepts it

**What changed**
- User (component): rows only for tokens of the customer realm's issuer (`SetCustomerIssuer`); an operator token
  on a customer route is refused. One address form (`NormalEmail`) and the binding rule (`MayTakeInvitation`) for
  both invitation kinds.
- Organization and Project invites (components): the token finds the invitation, the proven address decides; the
  wrong-address answer masks the address; token lookups limited per account. A project invitation's sender is
  checked again at accept, with the require-SSO rule for outside addresses (Project invites calls the SSO component,
  new relation `sso.Service.OutsideRequiredSSO`); the organization and project memberships are added in one
  transaction. A membership made by an invitation records how the member signed in (`joined`).
- Trust boundary "Identity matching by email" in C2: behaviour change, as above.

**Why**
- v0.15.0 item P1 of the sign-in design (rules M6, M8, M9.3 and finding F15 of its security review; TD3 of the
  tenancy plan): the token alone must never admit or prove anything, one person must have one proven row, and a
  project owner must not bring an outside address into an organization that requires SSO.

**Diagrams updated:** c2-containers.md (trust boundaries table), c3-components.md (C3a: the edges to `user.Repo`,
new edge `projectinvite` to Per-org SSO; Account, User, Organization, Project invites rows)

## 2026-12-06: PR #733 functions: the portal's side of public endpoints

**What changed**
- Functions, portal side: new `cloud_function_public.go` (the mark, the caller token route, the strip at the
  provider's save and in the deploy sync); the proxy routes take the public proxy's own token for public functions
  only; `function_hosts` holds labels and dates.
- Functions, cluster side: `SetExposure` and `Deployed.Marked`; `BuildDeployment` renders the mark.
- No new container or relation: the public `sandbox-proxy` is not built yet.

**Why**
- Groundwork for public endpoints, not offered in v0.15.0 (the provider's block stays off): a public function is served
  only while the operator's block and the member's choice both hold, its callers need a token the server minted, and the
  internet-facing proxy cannot wake a private one.

**Diagrams updated:** none (c2-containers.md and c3-components.md rows only)

## 2026-12-06: PR #734 the operator's certificate for sandbox-proxy (behaviour change, no new element)

**What changed**
- Platform runs (`internal/platformlife/sandbox_run.go`): with `spec.sandbox.tls.mode: secret` stage `workload-platform`
  writes the operator's stored certificate into `sandbox-system/sandbox-proxy-tls` in place of a self-signed one, after
  checking it again; one that no longer holds stops the run and the Secret keeps what it serves. Only the Secret
  changes, never a pod template.
- Platform settings (`internal/platformlife/certificate.go`, `internal/platform/admin/platform_cert.go`): new route
  `PUT …/installations/{id}/certificates/{use}` (use `sandbox` only). The check is `pve.CheckLBCertificate` plus three
  refusals (expired or not yet valid, an authority's certificate first, no name under the domain); the certificate is
  sealed with the portal's blob key in `platformSecret`, bound to the installation, the use and the fingerprint. The
  check, the seal and the open are callable for another use.

**Why**
- An operator with a wildcard from an issuer the clients already trust had no way to serve it: the save refused
  `tls.mode: secret`. It is also what the public function proxy of this release needs for its zone.

**Diagrams updated:** none (c3-components.md Platform runs row)

## 2026-12-06: PR #730 sandbox-proxy keeps function hosts to a source list (no new element)

**What changed**
- Sandbox proxy (`internal/sandboxproxy/fn.go`, `cmd/sandbox-proxy/main.go`): behaviour change.
  `FUNCTION_INTERNAL_SOURCES` (CIDR ranges, read at start, empty by default) serves a function host only to a peer
  address inside them; any other caller gets the unknown-host `404` before a lookup or a wake. The peer address alone
  counts, never a forwarded header. Empty keeps every caller served; sandbox hosts are not affected.
- No container, component or relation is added or removed.

**Why**
- A function host is internal, but whoever reaches the proxy's address could call it. The list is the proxy's part of
  keeping private functions private once a public path exists; the chart value that sets it comes later.

**Diagrams updated:** none (c3-components.md, row "Sandbox proxy").

## 2026-12-05: the E2B compatibility suite checks outbound allow lists (#565, tests and docs, no new element)

**What changed:** no component, container, route or relation, and no product code.

- `test/e2b-compat/compat.py` gains `egress_allow_lists`: three sandboxes in allow-list mode (by address, by domain,
  by wildcard), each blocked target with a control in the suite's open sandbox. The file now runs `main()` only as a
  script, so `test/e2b-compat/test_egress_checks.py` can load it and run the checks against a model of the policy: a
  self-test of the checker, which reads no product code. The `installer` job of `test.yml` runs it.
- `docs/e2b-compat.md`: the limits of a domain in `allowOut` (item 9 of "What does not work"), and what the new
  checks need from a location.

**Why:** plan v0.14.0, FW9. The relation "sandbox pod to the internet, filtered by its own Cilium policy" promised
allow lists by domain that the suite did not check, and the guide's one sentence on them was wider than what a domain
rule does: it allows addresses, one label deep, only after a lookup through the cluster DNS (any such lookup on the
sandbox's machine), and DNS itself stays open for every name.

**Diagrams updated:** none; no element of C1 to C3 moves.

## 2026-12-04: the VM template pipeline can install an OS from its release ISO (#676, Omarchy, no new element)

**What changed:** no container or relation. The container "VM template pipeline" (`images/build.py`) gained a
second way to make the template VM, selected by one key of a catalog entry (`"iso": True`):

- Clone mode, as before: vendor cloud image, base template, `images/packer/template.pkr.hcl` (`proxmox-clone`).
- ISO mode, new: Proxmox downloads the pinned release ISO to a store with `iso` content,
  `images/packer/iso/omarchy.pkr.hcl` (`proxmox-iso`, the same pinned plugin) creates the VM, the ISO installs
  itself from a `cidata` drive that Packer makes for the build, and `images/packer/scripts/base-omarchy.sh` adds
  the guest agent and cloud-init. `build.py` makes the login of the build (an SSH key and a random password) and
  deletes the installer ISO after the template is published. The same `cidata` drive also seeds the live ISO's
  own cloud-init, which gives the installed system a static address for the build (no DHCP needed).
- Shared by both, unchanged: pool `pc-templates`, the removal of the build identity, the smoke test, the removal
  of the build NIC, the tags, the prune, the manifest, `.github/workflows/vm-templates.yml` (one more choice,
  `omarchy`, by name only).
- `internal/cloud/pve/write.go`: `DefaultUserOf("omarchy")` is `omarchy`.

**Why:** Omarchy has no cloud image and no server edition; its supported install is the ISO. Like the clone
mode, the ISO mode needs only the static build address, gateway and nameserver. Nothing was built: the first
build is owed (`docs/template-os-baseline.md`).

**Diagrams updated:** none; the description of the VM template pipeline in the C2 container table names both
modes.

## 2026-12-04: sandbox-init runs the portal's EXEC and kills it at its timeout (#674, refs #665, no new element)

**What changed:** no container, component or relation. The helper every sandbox pod mounts gets one mode more, and
the existing relation "Portal API to the sandbox cluster" (exec over the API server's WebSocket) uses it.

- `cmd/sandbox-init`: `sandbox-init -exec <limit> <argv...>` (`exec.go`) runs argv in a process group of its own on
  the exec's stdin, stdout and stderr, and at the limit kills the group and exits 124; a command it cannot start is
  exit 127 with one line on stderr. `sandbox-init -ready -exec` exits 3: the answer to "has this runtime -exec".
  `internal/sandboxenv/exec.go` holds these codes for both sides.
- `sandbox.Service.Exec` (`internal/cloud/sandbox/service.go`) asks that question once per sandbox, before its first
  command, and keeps the answer on the Sandbox CR (`proxcloud.io/exec-kill`, dropped by `armStartup` when a sandbox
  is started from a saved CR). With `-exec` the command runs under it and the call gets 5 s more than the command,
  so the answer of a killed command arrives: `context.DeadlineExceeded` with the result. Without it the command runs
  as it is, as before. Only the exits 3 and 0 to 2 are kept; a question that timed out, and a wrapped command that
  a replaced runtime answers with "unknown arguments", are `ErrExecNotRun` (503), and the second drops the kept
  answer.
- `sandboxExec` (`internal/platform/project/cloud_sandbox.go`) writes the 504 with `errors.details: {stdout, stderr,
  truncated}`. In the same change, with no part in the model: an explicit 0 for `cpu`, `memoryGiB` and
  `timeoutSeconds` is refused.
- Tests: `TestRunExecKillsTheCommandsProcessGroupAtTheLimit`, `TestExecModeNeedsALimitAndACommandAndIsNeverPID1`,
  `TestExecAsksTheRuntimeOncePerSandbox`, `TestExecKeepsOnlyAnAnswerOfTheRuntime`,
  `TestExecDropsAnAnswerTheRuntimeNoLongerGives`, `TestExecReadsSandboxInitsAnswers`,
  `TestSavedStartupForgetsTheRuntimesAnswer`, `TestSandboxExecTimeoutCarriesTheOutputSoFar`.
- `docs/managed-sandbox.md` section 3.1.

**Why:** #665. `EXEC` answered 504 at the timeout while the command went on running in the sandbox: the exec API of
Kubernetes ends a call without ending its process, and nothing in the sandbox knew the deadline. The question to
the runtime is `-ready -exec` and not `-exec` alone because of the entry of 2026-11-08 ("sandbox-init runs the init
only as PID 1 without arguments"): a runtime older than that entry runs a second init on any argument but `-ready`,
and every later one answers `-ready -exec` with its ready check or with "unknown arguments". No command runs
twice: whether the runtime has the mode is never read from what a command wrote, and the one answer that is read
from a wrapped command's stderr ("unknown arguments", exit 2) only refuses that call and makes the next one ask.
The sandbox chart's runtime pin does not move here, so the kill starts on a node when its runtime image does.

**Diagrams updated:** none; in `c3-components.md` the helper node of the sandbox diagram now reads "read-only
snapshot and exec helper in every pod".

## 2026-12-04: a server's delete marks the rows of the volumes it keeps (#675, refs #663, no new element)

**What changed:** no container, component or relation. In the project handlers
(`internal/platform/project/cloud_writes_pve.go`) the delete of a Proxmox server that keeps its data volumes marks
their `VOLUME` rows as moving (`pveMarkKept`, with the provider's seed lock held, just before
`pve.Service.RetireServer`), has each row follow its disk onto the holder (`pveFollowKept`: `ChangeExternalID`, then
the disk's fresh data) and clears the marks it set (`pveUnmarkKept`, after the follow, and deferred).
`pve.Service.RetireServer` and `KeepServerVolumes` answer the volumes they moved (`pve.KeptVolume`: the old volid,
the holder, the slot). `cloud.Repo.MarkMovingIfUnchanged` is `MarkMoving` on a condition: one statement that writes
only while the row has the mark its caller read. The follow removes a row the new volid already has only when it is
this project's `VOLUME` row made since the delete marked. Also in this pull request, with no element either: a
rollback to a snapshot or a backup the server does not have answers 404 (`pve.NotFoundError`).

**Why:** a volume a server's delete kept got a new row (a new id, the derived name, a new bill item, #663): the
delete archived its row and the sync inserted one for the new volid. A follow without a mark lost to the sync the
task poller runs after the delete's own tasks. A retype and an attach take no lock the delete holds, hence the
condition on the delete's mark and on its clear.

**Diagrams updated:** none. `c2-containers.md`: the volume paragraph names the delete next to the retype and the
attach.

**Not verified:** on a lab.

## 2026-12-07: the platform BOM pins sandbox chart 0.2.3 (#792, no new element)

**What changed:** no component, container, route or relation. `deploy/platform/platform-bom.yaml` pins
`proxcloud-sandbox` 0.2.3 by the digest its tag published
(`sha256:baf084e834e57cef42be99e26b92ba43acd3f3d9d2dfe12275bec60b1a5c15b5`), with `upgradeFrom` 0.1.0, 0.2.1 and
0.2.2. From this BOM a platform with placement `shared` holds the Role `proxcloud-sandbox-prepull` of #788: the
portal's identity `sandbox-system/proxcloud-sandbox` may list the pods of `sandbox-system`, and nothing else is added
to its reach.

**Why:** the fix of image adoption on a shared platform is in the chart, and a chart reaches a platform only through
the BOM that pins it. The move from 0.2.2 adds the Role and its binding and changes no other object; with placement
`separate` both versions render the same objects.

**Diagrams updated:** `c2-containers.md`: the chart label names 0.2.3, and the sandbox chart row says 0.2.3 is
published and pinned from 0.14.3.

## 2026-12-07: PR #788 the sandbox identity lists the pods of its own namespace in mode shared (no new element)

**What changed:** no component, container or route. Chart `proxcloud-sandbox` 0.2.3 (`templates/identities.yaml`, the
two shared goldens) renders in mode shared a Role `proxcloud-sandbox-prepull` in the release namespace
(`sandbox-system`) with one rule, `list` on `pods`, and its RoleBinding to the portal's identity
`sandbox-system/proxcloud-sandbox`. That identity's reach on a shared cluster grows by that one read: the specs and
states of the pods of `sandbox-system` (the prepull, node-setup, telemetry, sandbox-proxy; no secret is in them). No
`get`, no `watch`, no subresource, no write, no Secret, no other namespace. Mode separate renders what 0.2.2 rendered.
0.2.3 is not published, and the platform BOM still pins 0.2.2.

**Why:** image adoption (`project.AdoptSandboxImages`, `sandbox.TemplateAdoptions`) lists the prepull pods of
`sandbox-system` with the sandbox provider's kubeconfig. In mode shared the identity held pod reads only in the `sb-*`
and `fn-*` namespaces it bound itself, so the API server answered `403` at every run and no template of a platform
with placement `shared` followed a new image (found on a site at v0.14.2). The installer's identity and mode separate
hold the read cluster-wide. The DaemonSet's status, readable by name, was weighed and not taken: it does not say which
digest a node holds or which node is not Ready.

**Diagrams updated:** `c2-containers.md`, the sandbox chart row (0.2.3 not published yet). The C2 chart label still
names 0.2.2, the version the BOM pins.

## 2026-12-05: the cluster read deletes a kept node group's replaced MachineDeployment (#714, refs #667)

**What changed:** no container or component. `kamaji.Service.PruneMachineDeployments`
(`internal/cloud/kamaji/service.go`) no longer deletes at once the MachineDeployment that the values do not render
when its node group is still in the values: it waits until the group's rendered MachineDeployments have the group's
count of ready replicas. The delete then comes from a second place: the read of a project's clusters
(`kamaji.ClusterSyncProvider.List`, `pruneReplaced`), which the services sync (`syncjob.syncKamajiService`) and the
tenant's list and read of a cluster (`refreshKamajiClusters`) run. So the relation of the API to the management
cluster has a write on a read path: a `GET` of a cluster, or the sync, can delete a MachineDeployment of that
cluster. A removed group's MachineDeployments are deleted as before, by `SET_NODE_GROUPS` and `UPGRADE` only. No new
rule: the pass reads with `get` and `list` and deletes with the `delete` of chart `proxcloud-platform` 0.1.4. The row
of Managed Kubernetes ([c3-components.md](c3-components.md)) says so.

**Why:** an upgrade or an edit that moved a kept node group to an image on other Proxmox nodes drained every worker
of the group with the answer, before one replacement existed. The object cannot be deleted by the request any more,
because the request ends before the replacements are ready, and without a later pass the old workers would stay and
be billed until the cluster's next edit: the defect of #667 again for this case. The sync is the pass that needs no
request; the read makes it follow the tenant's own polling.

**Files:** `internal/cloud/kamaji/service.go`, `internal/cloud/kamaji/syncprovider.go`, `docs/managed-k8s.md`,
`docs/api.md`, `internal/platform/mcp/tools_client.go`.

## 2026-12-05: the platform BOM pins platform chart 0.1.4 (#713)

**What changed:** no container, component or relation. The BOM components `capi`, `capi-tenant` and `platform`
name chart `proxcloud-platform` 0.1.4 by the digest the registry serves
(`sha256:5351624ffd0a90ce2ba803760a5e018bb7c6e7bad4591ec3635552036ec97e7a`), and list 0.1.2 and 0.1.3 in
`upgradeFrom`. The row of the chart in [c2-containers.md](c2-containers.md) says which BOMs pin which version.

**Why:** the delete of a MachineDeployment the cluster's values no longer render (#686) needs `delete` on
`machinedeployments.cluster.x-k8s.io` for the provider's service account. On a managed-services platform that
ClusterRole comes from this chart, and the `platform` Application reverts a hand-applied one, so the rule reaches
such a platform only through the BOM: at install, or with the upgrade to this BOM, whose plan has the chart's three
rows and replaces no machine.

**Files:** `deploy/platform/platform-bom.yaml`, `internal/platformlife/testdata/render-seed-argocd.golden.yaml`,
`internal/platformlife/testdata/upgrade/*/plan.golden.json`, `internal/platformlife/{bom,plan,sandbox_run,sandbox_functions}_test.go`,
`deploy/charts/README.md`, `docs/managed-k8s.md`.

## 2026-12-05: PR #712 MCP answers are not held by a proxy; consoles answer 404 for the API's paths (no new element)

**What changed**
- MCP server (`internal/platform/mcp/mcp.go`): behaviour change. Every answer of `/mcp` carries
  `X-Accel-Buffering: no` and `Cache-Control: no-cache, no-transform`, set by the gate on the writer itself (no
  wrapper, so the library's flush of each event reaches the connection). Row `/mcp` of the API surface in
  c2-containers.md.
- MCP server: one more public route, `GET /.well-known/oauth-protected-resource/mcp`, the RFC 9728 path form of the
  resource metadata, the same document as the root form (`pkg/auth/auth.go` lists it as public). Same row.
- Consoles (`web/nginx.conf`, one file for `web/client` and `web/admin`): behaviour change. `/mcp`, `/mcp/...` and
  `/.well-known/...` answer `404` in place of the single-page app's page; every other path is served as before.
- No container, component or relation is added or removed.

**Why**
- A client of protocol version 2026-07-28 opens a `subscriptions/listen` stream at connect; the server sends one
  event and keeps the stream open. Without the header, an nginx that buffers and speaks HTTP/1.0 to the API held
  that event, and the client waited out its own limit (60 s measured) before the connect went on.
- A client that builds the metadata URL from the resource's path was answered `401`, and a client pointed at a
  console hostname read HTML as metadata.

**Diagrams updated:** none (c2-containers.md, API surface table, row `/mcp`).

## 2026-12-04: the portal deletes the MachineDeployments a cluster's values no longer render (#686, refs #667)

**What changed:** no container or component. The relation of the API to the management cluster gains a second write on
Cluster API objects: `kamaji.Service.PruneMachineDeployments` (`internal/cloud/kamaji/service.go`), called after the
values change of the cluster actions `SET_NODE_GROUPS` and `UPGRADE` (`internal/platform/project/cloud_kamaji.go`),
deletes each MachineDeployment of the cluster whose name the Application's values do not render. The provider's
service account gets `delete` on `machinedeployments.cluster.x-k8s.io` (`deploy/mgmt-cluster/rbac.yaml`, chart
`proxcloud-platform` 0.1.4, not tagged or pinned by the platform BOM yet). The rows of the chart
([c2-containers.md](c2-containers.md)) and of Managed Kubernetes ([c3-components.md](c3-components.md)) say so.

**Why:** a node group taken out of a cluster kept its workers, as servers of the project and on its bill, until the
cluster was deleted. The removal was left to ArgoCD's prune, but Cluster API puts an owner reference on every
MachineDeployment, and ArgoCD does not prune an owned object that left the manifests. The grant is cluster-wide,
because the project namespaces are made at run time; the code confines it to the project's namespace, the cluster's
name label and a node group label, a name the values do not render, and nothing when the values render none. A
failed delete does not fail the action: the next edit or upgrade of the cluster sweeps again.

**Files:** `internal/cloud/kamaji/service.go`, `internal/platform/project/cloud_kamaji.go`,
`deploy/mgmt-cluster/rbac.yaml`, `deploy/charts/proxcloud-platform/{Chart.yaml,templates/provider-rbac.yaml}`,
`internal/platformlife/testdata/proxcloud-platform-platform.golden.yaml`, `docs/managed-k8s.md`.

## 2026-12-04: PR #682 SSO guard accepts the operator's realm-level providers (trust boundary, no new element)

**What changed**
- Trust boundary "Operator's realm-level IdP to customer realm": new row in c2-containers.md. A session whose `idp`
  claim names a provider the operator added to the customer realm for everybody is accepted next to organization
  providers and judged like a password session: enforced SSO applies, an account bound to an organization's provider
  stays closed to it, first sign-in binds nothing and joins nothing.
- Per-org SSO component (`internal/platform/sso/guard.go`): behaviour change. `Guard` asks the realm about an alias
  that is no organization's (`realmProvider`: `GET identity-provider/instances/{alias}` through the existing Keycloak
  Admin API client and service account, one answer kept a minute, three seconds at most; an answer counts as "on" only
  when it names the alias asked about). It is the guard's first
  call to Keycloak on the request path; the relation API to Keycloak Admin API already existed. Turned off or
  deleted in Keycloak, or no answer: refused.
- `internal/platform/user/user.go`: `users.ssoAlias` holds only an alias in the product's `org-` namespace
  (`OrgIdPPrefix`, `OrgAlias`); a stored alias of another kind reads as no binding.

**Why**
- The self-hosting guide promises social sign-in for everybody as realm configuration. The guard accepted such an
  alias only while no organization had a provider: on a site with one organization provider, people signed in through
  Google or Microsoft got "Your organization's single sign-on is turned off" on every request. The realm is asked,
  and no list is configured, so an operator does nothing after adding a provider; the `org-` namespace is excluded so
  that an organization's provider a replica does not know yet never escapes the verified-domain rule.

**Diagrams updated:** none (c2-containers.md trust-boundary table, c3-components.md Per-org SSO row, c4-code.md
sequence (d) note).

## 2026-12-04: the nightly run can be started by hand (#652, CI only, no new element)

**What changed:** no container, component, relation or behaviour of the product.

- `.github/workflows/test.yml`: trigger `workflow_dispatch` (no inputs); every condition on `schedule` also holds for
  it (`-count` 20, limits of 320 and 330 minutes); `nightly-issue` (`issues: write`, no checkout) runs on a red
  nightly run of `refs/heads/main` only.
- `.github/scripts/release_policy.py`: command `nightly` judges the newest completed `schedule` run of `test.yml`
  on `main` and every completed `workflow_dispatch` run on `main` created at or after it (all of them while no
  scheduled run has completed); each red one needs a triage verdict naming it, so only a newer scheduled run clears
  a red run and a run started by hand never does; a run on another branch never counts.
- Tests: `test_release_policy.py`, `test_go_test_split.py`, `test_ci_gates.py`. Docs: `docs/ci-release.md`.

**Why:** GitHub never started the first scheduled slot, and the tag gate refused every tag while no nightly run had
completed. Anyone who can start a workflow can already push to the repository, so a run started by hand adds no
new trust.

**Diagrams updated:** none (no element changed).

## 2026-12-03: the axe helpers of the console e2e specs no longer skip primary buttons (refs #575, tests only, no new element)

**What changed:** no container, component, relation or behaviour of the product.

- `web/admin/e2e/{platform,platform-sandboxes,platform-functions,setup}.spec.ts`, `web/client/e2e/functions.spec.ts`,
  `web/client/e2e/a11y-audit.mjs`: the `.exclude('button[class*="bg-primary"]')` and
  `.exclude('a[class*="bg-primary"]')` calls are removed from their axe checks.

**Why:** #575 made primary buttons near-black on Blaze Orange (5.9:1) and removed the white-on-orange exception
from both `e2e/a11y.spec.ts`. These six helpers kept it, so a primary button whose contrast regressed would still
pass on the Managed services, Platform setup and Functions pages.

## 2026-12-03: clone lock backoff, the create's gate asked again, liveness asks the API port (#644, closes #595, no new element)

**What changed:** no container or relation; two behaviour changes in components.

- Proxmox servers (`internal/cloud/pve/write.go`): `CreateServer` and `cloneRetry` retry a refused clone (`can't
  lock`, `already exists`) through `retryClone`: a jittered wait doubling from 0.5 s to 15 s, until the caller's
  context ends (was three tries within about 3 s). `CreateServerReq.StillWanted`, asked just before the build gets
  its name; an error goes through `undoCreate`.
- Project handlers (`internal/platform/project/cloud_writes_pve.go`): `stillWanted` reads the project again and runs
  `refuseNewUsage` on it, passed to every Proxmox server create (`pveBuildServer`, tenant servers and load balancer
  appliances).
- Health (`internal/health/health.go`, `cmd/api/main.go`): `Handler.Live` and `Answers`; liveness on the management
  port asks the API port (`127.0.0.1:<server.port>/openapi.json`, a new connection each time) and stays `UP` while
  draining.
- Diagrams: `c4-code.md` sequence (a) (the retry, the recheck and its undo), `c3-components.md` (Health row).
- Tests: `building_test.go`, `rebuild_test.go`, `drain_test.go`, `cloud_create_gate_integration_test.go` (in the
  project integration list of `test.yml`). Docs: `docs/cloud-integration.md`, `docs/architecture.md`, `CHANGELOG.md`.

**Why:** the post-merge triage of #583 and #585 on #595 left three items for after v0.13.0. A burst of creates on
one template failed on the template's clone lock while the first clone still copied its disk. A create that finished
after the project's teardown had read its pool left a server in a project on its way out, since the gate ran only at
the request. The probes reach the management port only, so an API port that stopped answering was never restarted.

## 2026-12-03: the stale build sweep takes rebuild donors and reports locked leftovers (#640, refs #583, no new element)

**What changed:** no container, component or relation. `pve.Service.RebuildServer` (`internal/cloud/pve/write.go`)
names its disk donor `pc-img-build-rebuild-<unix>-<server>` (`newRebuildDonorName`), the time the rebuild began, in
place of `pc-img-build-rebuild-<server>`. `pve.Service.RemoveStaleBuilds` (`internal/cloud/pve/building.go`) destroys
an unlocked donor of the project's pool older than `BuildingGrace()` as it does a build-named VM, without answering
its vmid (a donor holds no address, so the sync frees nothing and writes no audit event for it), and logs a WARN for
a build or donor past the grace that is still locked, which it leaves as before. `pve.ReservedName` is the name rule
of server create, rename and image create (`vmNameErr`) and of image import (`validateImageImport`): a name under
`pc-img-build-`, or one that would read as a donor's under it, answers 400 like a build name.

**Why:** `dropLostClone` leaves the donor when it cannot confirm the clone task stopped, and nothing swept the
`pc-img-build-` prefix, so the donor and its full disk stayed in the pool for good. A stale build whose lock outlived
its task was skipped without a line, so nobody learned that it needed `qm unlock`. A sweep that destroys by name needs
names no tenant can give: create and rename took any DNS name but a build name, so a server named like a donor would
have been destroyed with its addresses left held, and one under `pc-img-build-` was already left out of the sync and
the bill.

**Diagrams updated:** `c4-code.md`, sequence (a): the sweep's step.

## 2026-12-03: an Idempotency-Key is the caller's, and the body is kept as an HMAC (#639, refs #585, no new element)

**What changed:** no container, component or relation. `project.Handler.idempotentCreate`
(`internal/platform/project/cloud_idempotency.go`) remembers a key per project and caller: the record's id is the hash
of the project, the token's issuer and subject and the key, and a request without a caller in its context ignores
the header. The request hash is an HMAC-SHA256 of the body under a key derived from the encryption key
(`proxcloud.encryption.default.key`, label `proxcloud/cloud-idempotency/v1/request`); `SetIdempotency` takes that key
and `cmd/api/main.go` passes it.

**Why:** two members of a project who sent the same key and body shared one record. For a keypair, a user's resource
with no project, the replay's project check let the row through, and the second member was answered with the first
member's keypair row and got no keypair of their own. The plain SHA-256 of a server create's body, which carries its
`adminPass`, let whoever reads the `cloudIdempotency` table test guesses of that password for 24 hours; the seed keeps
only a bcrypt hash. The label keeps the HMAC from ever equalling a key the strict-blob scheme derives from the same
secret. The integration test now covers both, and the replay's project check, whose removal left it green.

**Diagrams updated:** `c3-components.md`, the Request limits row.

## 2026-12-03: a server create makes the quota reservation table until it exists (#637, refs #583, no new element)

**What changed:** no container, component or relation. `Handler.reservePVEServer`
(`internal/platform/project/cloud_quota_reserve_pve.go`) creates the `pveQuotaReservation` table (and reads the
project's rows, which creates theirs) before its transaction until that has worked once in the process; it was a
`sync.Once`, so a first attempt that failed was never repeated. `cloud.Repo.ensure` (`internal/cloud/repo.go`), the
same step for the cloud resource tables before a row write, kept its first error for good; it now tries again too.

**Why:** one failed first attempt (a short database outage) left the table missing, so the reservation inside the
transaction failed and every server create on that API pod answered 503 until the pod restarted.

**Diagrams updated:** none (the create-server sequence in `c4-code.md` is unchanged).

## 2026-12-03: a server create compares the root disk in bytes before growing it (#636, refs #583, no new element)

**What changed:** no container, component or relation. `pve.Service.growRootDisk` (`internal/cloud/pve/write.go`),
the root disk step of `CreateServer`, reads the boot disk's size with `diskSizeBytes` and skips the grow only when
it is at least the requested GiB in bytes, as `ResizeServer` does. It used `ParseDisks`' `SizeGiB`, which rounds up.

**Why:** a template disk of `3584M` counted as 4 GiB, so a 4 GiB request was not grown and the server got 3.5 GiB
while it was reported and billed as 4 GiB. Before #583 the grow always ran.

**Diagrams updated:** none (the create-server sequence in `c4-code.md` is unchanged).

## 2026-12-03: a swept build's addresses are freed right after its destroy (#635, refs #583, no new element)

**What changed:** no container, component or relation. `pve.Service.RemoveStaleBuilds`
(`internal/cloud/pve/building.go`) takes a callback, called right after each destroy it confirmed with the vmid and
the time the destroy began, instead of answering the vmids at the end of the sweep. The services sync
(`syncjob.removeStaleBuilds`) frees the VM's addresses in that callback with the new
`PublicIPRepo.ReleaseServerBefore` (`internal/platform/project/publicip_pve.go`): the project's allocations of that
vmid made before the destroy began, on a context of its own (30 s, not ended with the sync's).

**Why:** the release ran after the whole sweep on the project's sync context, by service and vmid only. A context
that ended after a destroy (the 5-minute project bound, the run limit, the scheduler's drain at shutdown) left the
allocation held for good, flagged by the state sampler's orphan pass every minute, which then skipped the project's
floating IP rows. A vmid freed early in a long sweep could also be a new create's by the time of the release.

**Diagrams updated:** `c4-code.md`, sequence (a): the sweep's release step.

## 2026-12-03: each time unit of a bill item is capped on its own rules (Closes #596, no new element)

**What changed:** no container, component or relation. In `internal/platform/pricing/bill_build.go`,
`updateBillItems` and `ProjectedAccrual` measure a pass's cap against this time unit's share of the item
(`ownApplied`, `capAt`): once another time unit has charged the item, the applied amounts of the rules tagged
with this time unit, capped at the pass's cap; the rest of the net stays the other time units' share. The item's
net is that rest plus this time unit's capped amount. Each applied rule records the time unit of the pass that
charged it (`BillItemAppliedPricePlanRule.TimeUnit`, set at creation and by `tagTimeUnit` before the gate), so a
rule replaced mid-month still counts as its time unit's. An untagged entry whose rule no longer rates the item
(written by an older build before a replacement) keeps the item on the old cap for the month. `billing.ProjectMonthEnd` no longer passes a running net:
`ProjectedAccrual` lost its `net` parameter.

**Why:** the cap is one time unit's (limit × this pass's rules), and it was compared with the net of every time
unit on the item, then the whole net was clamped to it. A type priced by an hour rule of 0.064 and a month rule
of 10 stopped its hours at 564 and billed 46.08 instead of 56.08; with a month rule of 100 the hours never
charged. The forecast had the same gate. Counting only the rules of the pass's results would charge a month rule
replaced mid-month a second time; the tag keeps it. An item only one time unit has charged keeps the old cap, so
the seed's plans (one time unit per type) bill as before.

**Diagrams updated:** `c4-code.md`, the billing row of `SaveChargingToBill` (`ownApplied`, new line numbers).

## 2026-12-03: a deleted project's final charge alerts only when something is left to charge (#633, no new element)

**What changed:** no container, component or relation. `billingjob.Service.chargeProjectAt`
(`internal/platform/billingjob/stopped.go`), on the side that charges (`ChargeStoppedProject`, the profile a project
leaves in `settleMove`), reads the cycle's issued bill (`pricing.Repo.IssuedBill`, `internal/platform/pricing/billrepo.go`,
also used by `ChargeBillingResources` now) and skips the charge when `pricing.ChargedUpTo`
(`internal/platform/pricing/bill_build.go`) finds every item of the project with its minute or hour watermark at or past
the end of what it ran. Anything left still goes to `ChargeBillingResources`, which answers `ErrChargeReconciliation`.

**Why:** a project stopped in the last half hour of a month, with a deletion cascade failing past the bill send at
00:30, got `ErrChargeReconciliation` at every sweep (once a minute), each logged as
`alert=project_final_charge_unbilled`, although the held passes at 00:00 had billed the unit it stopped in.

**Diagrams updated:** `c4-code.md`, the billing rating table: a row for `ChargeStoppedProject` and `ChargedUpTo`, and the
line references of `ChargeBillingResources`, `MoveProject`, `MoveOrganization` and `settleMove` refreshed.

## 2026-12-03: the billing configuration's writes validate `settings.timeUnitLimits` (#630, refs #588, no new element)

**What changed:** no container, component or relation. `admin.billingConfigCreate` and `billingConfigUpdate`
(`internal/platform/admin/billingconfigmut.go`, the operator's `POST` and `PUT /api/v1/admin/billing/configuration`)
run `validateTimeUnitLimits` before they store: `400` unless the keys of `settings.timeUnitLimits` are `minute`,
`hour` or `month` and the values whole numbers with `month` 1, `hour` at most 744 and `minute` at most 44640. Absent,
`null` or 0 keeps the default, in the charge and now also in the price display
(`project.timeUnitSizeInMonth`, which multiplied by a stored 0).

**Why:** since #588 `billingjob.Service.billingContext` reads the setting into the charge, as whole numbers, and caps
each cadence at it. The writes stored it unchecked: `hour: 730.5` made every charge pass and the forecast fail on the
read, and `month: 2` charged a month rule twice.

**Diagrams updated:** none (a check inside the admin component).

## 2026-12-03: the operator realm takes no password grant, the seed signs with an Admin API key (#628, refs #593)

**What changed:** a trust boundary, no container or component. The realms `keycloakConfigCli` derives (chart
`templates/keycloak/config-cli.yaml`) and the Compose realm generated from it (`deploy/compose/keycloak-config/master.json`)
set `directAccessGrantsEnabled` false on `proxcloud-admin` and on `proxcloud-admin-api`, which has no flow left on
them. `deploy/seed/seed-operator.py` signs its calls to `/api/v1/admin/**` with an Admin API key (SigV4, the signer
of `installer/library/proxcloud_api.py`) from `PROXCLOUD_ADMIN_KEY` instead of a password-grant token, and installer
stage 60 (`installer/playbooks/60-register.yml`) hands it the key it already mints.

**Why:** the seed was the only reason the operator client kept the password grant, and with it the operator's name
and password gave a token for the operator routes without the browser flow, so without WebAuthn or an identity
provider's sign-in. `proxcloud-admin-api` had the same grant as its only flow, and its tokens open the Admin API.
Keycloak's `admin-cli` keeps the grant; its `azp` is refused by both gates.

**Diagrams updated:** `c1-context.md` (the platform operator row) and `c2-containers.md` (the `/admin-api/v1/**`
row): the admin-api realm's bearer path needs a client with a flow, which the derived realms do not give.

## 2026-12-03: Compose TLS mode `acme-dns-cloudflare` may skip the authoritative name server look-up (#647, deployment, no new element)

**What changed:** no container, component or relation. In the one-host Compose install (`deploy/compose`),
`traefik-acme-dns-cloudflare` runs with
`--certificatesresolvers.le.acme.dnschallenge.propagation.disableanschecks=${ACME_DNS_DISABLE_ANS_CHECKS:-false}`
and `--certificatesresolvers.le.acme.dnschallenge.propagation.delaybeforechecks=${ACME_DNS_DELAY_BEFORE_CHECKS:-0s}`.
`proxcloud-up.sh install --acme-dns-disable-ans-checks` writes `true` and `60s` to `.env` (kept by a re-run and by
`upgrade`, `--no-acme-dns-disable-ans-checks` writes `false` and `0s`). The README lists the zone's authoritative
name servers (port 53) among the outbound needs of the mode, beside `1.1.1.1` and `1.0.0.1`. Tests:
`deploy/tests/test_compose_production.py`.

**Why:** with the look-up on, the host must reach the zone's authoritative name servers directly, with queries that
ask for no recursion. A network that answers every DNS query with a resolver of its own refuses those queries, and
no certificate was issued ("NS … returned REFUSED", the fresh install of 2026-12-03). With the option, the host needs
the recursive resolvers only; Let's Encrypt still reads the record from Cloudflare over the internet. Skipping the
look-up alone made Traefik ask Let's Encrypt 2 s after the record was made ("NXDOMAIN"), hence the 60 s wait.

**Diagrams updated:** none (no element of C1 to C3 moves; the sentence on the Compose install in `c2-containers.md`
stays true).

## 2026-12-03: organization members join by invitation (refs #592, no new element)

**What changed:** no container or relation; the Organization component gains `invite.go` and the collection
`organizationInvite`. `POST /organizations/{id}/member` stores an invitation (email, role, projects, token, sender,
expiry of 7 days) and mails it with `send_invite_to_organization` through the mail service the project invitations
already use; it no longer writes `organization_members`. `/organization-invites/*` lets the invitee list, accept and
decline. Accept writes the membership through `Repo.AddMember` and the projects through the project service, as the
direct add did. The operator console's add (`admin.organizationAddMember`) is unchanged.

**Why:** the direct add put any verified account into an organization without its consent, and its `400` for an
unknown address told any account that can create an organization whether an address is registered.

**Diagrams updated:** `c3-components.md`, the Organization row.

## 2026-12-03: CI runs the console entrypoint with hostile values (refs #580, test harness, no new element)

**What changed:** no container, component, relation or behaviour of the product. `web/tests/test_runtime_baseline.py`
gained `EntrypointTests`: it runs `web/docker-entrypoint.sh` with its two output folders moved to a scratch folder
and `nginx` a no-op on `PATH`, for `PROXCLOUD_APP=client` and `admin`, with a quote, a backslash, `<` and a newline in
the API URL, the issuer and the client id. It reads `config.js` back as JSON and checks `security-headers.conf`:
`nosniff`, `X-Frame-Options: DENY`, the policy's `script-src` with no `'unsafe-inline'` or `'unsafe-eval'`, and nothing
of a hostile issuer or of a refused `PROXCLOUD_CSP_CONNECT_SRC` source in the file. The installer job already runs this
file.

**Why:** nothing in CI exercised #580's browser hardening. Removing the policy's `add_header` line or the escaping in
`js_string` left every check green, and `web/test-public-file-modes.sh` needs the built images and is not in CI.

**Diagrams updated:** none.

## 2026-12-03: the operator realm `master` keeps one-minute access tokens (#622, refs #580, no new element)

**What changed:** no container, component or relation. The keycloak-config-cli import the chart derives
(`deploy/charts/proxcloud/templates/keycloak/config-cli.yaml`) sets `accessTokenLifespan` to 60 s on the realm
`master` and 300 s on the other derived realms; it was 300 s on all of them. The Compose install's copy,
`deploy/compose/keycloak-config/master.json`, is regenerated from it.

**Why:** #580 set 300 s everywhere to cap a stolen access token at five minutes, but Keycloak's default on `master`
is 60 s, so the operator's tokens, the Keycloak admin console's and `admin-cli`'s included, lived five times longer.
The import sets 60 s rather than leaving the field out, since keycloak-config-cli keeps a value its import does not
name and a site on 0.13.0-rc.2 would keep 300 s.

**Diagrams updated:** none; the Keycloak row of `c2-containers.md` stays as it is.

## 2026-12-03: operator membership writes go through the organization's rules (#620, refs #586, no new element)

**What changed:** no container or component. Admin → Organization is now a relation: the operator's
`PUT /admin/organizations/{id}/member/{sub}/role` and `POST /admin/organizations/{id}/member`
(`internal/platform/admin/organization.go`) call `org.Repo.ChangeMemberRole` and `org.Repo.AddMember`
(`internal/platform/org/membership.go`) through a field of `admin.Repo`, in place of their own writes to
`organization_members`. `POST /admin/project` (`admin/projectmut.go`) refuses a `userIds` entry who is not a member of
the organization, with the check `POST /admin/projects/manage` already makes.

**Why:** the operator writes skipped the rules #586 put on the customer console. An operator could demote the only
owner, after which nobody could grant `OWNER` again; a re-added former member got their old project `OWNER` rows back;
and the project create wrote memberships for people outside the organization, which open nothing since #586.

**Diagrams updated:** `c3-components.md`, the Organization row names `membership.go` and its writers.

## 2026-12-03: change log entries are fragments, joined at the release (#625, process, no new element)

**What changed:** no container, component, relation or behaviour of the product. An entry of this change log is now a
file of its own, `docs/architecture/c4/changelog.d/<slug>.md`, in the format of
[README.md](README.md#changelog-entry-format); the release pull request of a final puts the fragments on top of this
file, newest date first, with
`.github/scripts/assemble_changelog.py join`, and deletes them. The same holds for `CHANGELOG.md` with
`docs/changelog.d/`. `test.yml`, job `rebrand-gate`, fails a pull request that edits this file without being a
release pull request, and a C4 fragment that does not start with `## YYYY-MM-DD: <title>` or holds two entries. The
previous-backend term check skips the fragments as it skips this file.

**Why:** almost every pull request added an entry on top of this file, so two open pull requests always conflicted
here, and a `merge=union` rule kept in one clone hid that locally while GitHub, which ignores `merge=` attributes,
showed the conflict (88 of the 93 merges where both sides touched it). A fragment is a new file: no two pull requests
change the same lines.

**Diagrams updated:** none; the maintenance rule in `README.md` names the fragment.

## 2026-12-02: tests for the password mask, the billing strip and unrated prices of the customer console (#619, tests only, no new element)

**What changed:** no container, component, relation or behaviour of the product. `web/client/e2e/server-create-preview.spec.ts`
(new) and `web/client/e2e/billing.spec.ts` test three guards of `web/client`: the masked password in Create server's
request preview and its Copy button (`CreateServerPage.tsx`), the postpaid case and the days of credit left of the
billing summary strip (`BillingLayout.tsx`: `creditLeft`, `dailyBurn`), and a zero price shown as no price
(`serverFields.ts`: `monthlyPrice`). The mock API (`src/mocks/handlers/billing.ts`, `cloud.ts`) takes the hooks
`__mockBillingSummary`, `__mockCostInfo` and `__mockPrices` for them.

**Why:** each guard could be removed with every client suite still passing; a password in the preview is one a
screen share or a pasted request shows.

**Diagrams updated:** none.

## 2026-12-02: the consoles' route manifests match their routers (#617, no new element)

**What changed:** no container, component, relation or key flow. Test and mock code of `web/client` and `web/admin`:
the route manifests `e2e/routes.ts` list exactly the routes of `src/App.tsx`, a new `e2e/route-manifest.spec.ts` in
each console checks that, and the client mock (`src/mocks/handlers/people.ts`) answers
`GET /organizations/{id}/sso`. One layout class in the client's `SsoPage.tsx`, and a text color on the
connection-failed overlays of `ServerConsolePage.tsx`.

**Why:** eight client entries named routes that no longer exist and fell to the catch-all (the dashboard), and ten
pages of the two consoles had no entry, so the screenshot and accessibility suites checked the dashboard nine times
and never opened those pages.

**Diagrams updated:** none.

## 2026-12-01: the client console's firewall pages (no new element)

**What changed:** no container, route or relation; the client console (container `web/client SPA`) reads and sends
what the API of v0.14.0 already has:

- `web/client/src/pages/network/SecurityGroupDetailPage.tsx`: the rule form (direction, the API's protocols, ICMP
  type and code, a remote group, the project's networks that qualify for it), the rule list as the firewall holds
  it (`action`, `enabled`, `macro`, `source_port`, `local_ip_prefix`, `icmp_type_name`, `remote_group_id`), the
  answer's "Enforced on N of M". `ruleData` builds `ADD_RULE` and `UPDATE_RULE` from the whole form, so an edit
  sends the rule's ICMP type, code and group back (`UPDATE_RULE` replaces the whole rule).
- `SecurityGroupsPage.tsx`: the group's description at create, refusals in the dialog.
- `ServerDetailPage.tsx`: the outbound switch (`SET_EGRESS_POLICY`, the row's `egressPolicy` / `egressEnforced`).
- `components/firewall-banner.tsx`, `lib/hooks.ts` `useFirewallNotEnforcing`: the banner from `firewallEnforced`
  on the compute service of `GET /project/{id}/service`.
- Mocks and `e2e/security-group-firewall.spec.ts` (axe, light and dark).

**Why:** the "later" group's console PR (plan v0.14.0, FW8): the API's rules by group, ICMP types, protocols,
descriptions, limits, the server's outbound filter and the enforcement state reach a tenant who does not use the
API.

**Diagrams updated:** none (pages inside the existing client container).

## 2026-12-01: an outbound filter per server (no new element)

**What changed:** no container, route or relation; one collection and one sync step. Inside "Project API to
Proxmox VE":

- `internal/cloud/pve/egress.go`: `DenyEgress` (the platform's DNS rules on the VM, comment `proxcloud:egress`, UDP
  and TCP 53 to `EgressResolvers`; then `firewall=1` on every NIC; then `policy_out=DROP`), `AllowEgress`
  (`ACCEPT` first, then the rules), `ReadEgress` (the sync's check), `EgressTarget` (refuses a worker and a load
  balancer's VM inside the service), `GroupServers` (the "N of M" of an outbound rule's answer; N counts only a
  record whose last read found the server filtered). `setEgressRules` also removes a second copy of a platform
  rule, so a duplicate (a create and the sync's repair adding one at once) cannot keep the sync writing and auditing
  the server on every pass.
  `vmFirewallOptions` lost `policy_out`, so `SecureVM` (every NIC change) keeps it; `CreateServer` writes it from the
  request before the first boot.
- `internal/platform/project/cloud_egress_pve.go`: `SET_EGRESS_POLICY`, the create's `egressPolicy`, the collection
  `server_egress_policies` (what was asked: provider, vmid, the VM's uuid, who, when, the last check), the row's
  `egressPolicy` / `egressEnforced` stamped on read, and `ReconcileServerEgress`, which the provider sync
  (`syncjob.syncProxmoxService`) runs per project: read, and write back a server that does not read as filtered,
  with an audit row.
- Tests: unit `pve/egress_test.go` (both zone kinds, the order of writes, a failed step, the refusals, every other
  write path keeping `DROP`, a create from an image of a filtered server, and a scan that only `egress.go` and the
  platform's own VMs name `policy_out`); integration `TestServerEgressPolicy`, `TestServerEgressSyncRepairs`,
  `TestSecurityGroupEgressRuleSaysWhereItIsEnforced`.

**Why:** the "later" group's egress filtering for servers (plan v0.14.0, FW6). Proxmox holds what is enforced and the
record what was asked; the cache row is neither, because three paths replace its data with a fresh read and a missed
carry would reopen a server. The spike (V4, V6) measured the DNS opening each zone kind needs and that a rebuild, a
resize, a move and a snapshot rollback keep the filter, so the check repairs a restore from a backup and hand edits.

**Diagrams updated:** none (behaviour inside existing components; `c4-code.md` C4.2 table rows).

## 2026-12-01: no VM ever names a security group that does not exist (no new element)

**What changed:** no component, container, route or relation. Inside "Project API to Proxmox VE"
(`internal/cloud/pve`):

- A lock per provider, held in the API process (`groupLocks`, `Service.lockGroups`, `firewallsvc.go`), taken by
  every path that makes a VM reference a group (`AttachSecurityGroup`; `CreateServer` and the worker firewall pass
  through `addGroupRefs`, which checks the group is there first) and by every group delete (`DeleteSecurityGroup`,
  `DeleteProjectSecurityGroups`, `DeleteWorkerGroup`, `UnsecureClusterWorkers`).
- `DeleteSecurityGroup` reads the users itself (`groupUsers` over `poolFirewallVMs`: every VM of the pool, image
  builds and holders included; an unread one refuses) and refuses with a `ConflictError` naming all of them. The
  handler's own read (`SecurityGroupInUse`) is gone.
- `DeleteProjectSecurityGroups` follows rule A4: every VM's `GROUP` rule naming a project group, then the groups'
  rules, then the groups.
- Tests: unit `groupdelete_test.go` (the refusal, two concurrent loops, the teardown order, a create, a release);
  integration `TestSecurityGroupDeleteNamesEveryServerThatUsesIt`.

**Why:** the firewall spike of v0.14.0 (V9) found that Proxmox deletes a referenced group with a 200 and the node of
a VM that still names it stops applying firewall changes. The check before a delete was in the handler, apart from
the delete, and attach took no lock, so the two could interleave.

**Diagrams updated:** none (behaviour inside existing components).

## 2026-12-01: the Proxmox state sampler reads each VM once a pass (one table row)

**What changed:** no container, component or relation. `samplePVE` (`internal/cloud/syncjob/pve_meter.go`) runs its
pass under `pve.WithPassReads`: within the pass, `inventoryRead` (`internal/cloud/pve/vm_inventory.go`) answers a VM's
config, its pending list and an `/access/permissions` path from the first read. The census reads (VM page, pool,
`/nodes`, `/cluster/status`, the ACL tree, `/cluster/nextid`) are not kept, so every proof still reads them.
`ProveVMAndAddressUnused`, which frees an address, drops the pass's answers and reads every config before and after.
The 15-minute sync does not use it.

**Why:** a site's check of 2026-12-01 (finding 2): about 80 GETs a minute for three tenant VMs, because the SERVER and
IMAGE inventories and the incident observation of one pass each read and re-proved every VM (six times each).

**Diagrams updated:** `c3-components.md`, the row "Proxmox state sampler". No element or relation is added.

## 2026-12-01: node visibility of the PVE incident observer on the documented grants (one table row)

**What changed:** no container, component or relation. `pve.ObserveNodes` (through `nodeAuthority`) no longer
reads `Sys.Audit` on `/access` and the ACL list; it proves the token's own `Sys.Audit` on `/` and on
`/nodes/<node>` for every member of `/cluster/status`, before and after the census as before. A privilege the
token's own permissions do not show is a typed error (`missingPrivilegeError` in `vm_inventory.go`) that the
observer maps to `VISIBILITY_UNTRUSTED`; unreadable permission data stays `MALFORMED`.

**Why:** the documented grants (docs/proxmox-permissions.md) give nothing on `/access`, so on a site set up as
documented the observer opened a permanent `VISIBILITY_WARNING` with evidence `MALFORMED` (site check of
2026-12-01, finding 1).

**Diagrams updated:** `c4-code.md`, "Operator PVE incident observations": the row `pve.ObserveNodes`. No element
or relation is added.

## 2026-11-30: a security group rule can allow the members of a group; group deletes and attaches share one lock (no new element)

**What changed:** no component, container or route. One relation gains a kind of object: "Project API to Proxmox VE"
now also writes cluster IP sets for security groups (until now only the sandbox firewall wrote cluster IP sets).

- New file `internal/cloud/pve/memberset.go`. A rule's remote can be a group of the same project: the members are
  kept in the cluster IP set `<group id>-m` (comment `st:<project>:members:<group name>`), the rule's remote is
  `+dc/<set>`. `RemoteGroupRef` and `RemoteGroupOf` are the only two places that form or read that name.
  `ensureRuleRemote` (called by `SGAddRule` and `SGReplaceRule` before the write) resolves the group against
  Proxmox, refuses a member without an assigned address, and makes and fills the set. `ReconcileMemberSets` is the
  provider sync's pass; `RemoveMemberAddresses` takes addresses out of every set of a project.
- Two new fields on `pve.Service`, both wired in `cmd/api`: `FirewallLock` (`lock.ShedLock.Wait`, one name per
  provider, `pve-firewall-<service id>`) and `MemberAddrs` (`project.MemberAddrs`: the allocation rows of table
  `pvePublicIp`, `net0` rows per vmid and the worker addresses of a cluster's reservation). Without `MemberAddrs` a
  rule by group is refused; without `FirewallLock` (tools, tests) the lock is a slot in the API process
  (`groupLocks`).
- Under that lock now: `AttachSecurityGroup`, `DetachSecurityGroup`, `DeleteSecurityGroup`, `SGAddRule`,
  `SGReplaceRule`, `SGDeleteRule`, `DeleteProjectSecurityGroups`, `DeleteWorkerGroup`, `UnsecureClusterWorkers`,
  the create-and-fill of the default group and of a cluster's group, the group attach of `CreateServer`
  (`attachNewServer`, which looks the groups up again after the clone), `ReconcileMemberSets`.
- `DeleteSecurityGroup` reads every VM of the pool itself (`groupUsers`, all named in the refusal) and refuses a
  group a rule of another group names (`refuseNamedGroup`); `SecurityGroupInUse` and the handler's call of it before
  the delete are gone.
  `DeleteProjectSecurityGroups` is: every VM's references, all rules, the groups, the sets.
  `DeleteWorkerGroup` (a cluster's release, in the background) deletes the rules that name the cluster's group
  first.
- `project.PublicIPRepo` has a second hook, `leave`, beside `guard`: `release` and `ReleaseIfUnchanged` call it for
  `net0` and reserved rows before a row is deleted, and an error keeps the row.
- `sgRuleFromPayload` takes `remoteGroupId`; `listedGroupRule` lists `remote_group_id` for a set of one of the
  project's own groups; `SecurityGroupSyncProvider.NamesMembers` tells the sync whether a project has such a rule.
- `Client.DeleteClusterIPSetEntry` (`firewall.go`).
- Tests: unit `internal/cloud/pve/memberset_test.go` (thirteen tests, one of them a whole tenant life run once per
  Proxmox call with that call failing), `TestKamajiWorkerAddresses`; integration
  `test/integration/security_group_remote_test.go` (three tests).
- `docs/api.md`, `docs/cloud-integration.md`.

**Why:** the fourth change of the firewall work of v0.14.0, built the way the lab run of 2026-11-30 decided. A
rule that names a missing set is dropped and everything else goes on working, so member sets are cluster sets and
the order is set before rule, rule before set. A server that names a missing group stops every firewall update on
its node, silently, so the look at the servers and the delete became one step under a lock that every attach
takes. On a DHCP zone a guest sent from a member's address in 40 of 40 tries, so membership there is refused, not
approximated.

**Diagrams updated:** no element of C1 to C3 moves. `c2-containers.md`: the proxmox-firewall row of the Proxmox
table names the member sets.

## 2026-11-30: a security group rule can name an ICMP type, more protocols, and a group has a description (no new element)

**What changed:** no component, container, route or relation. Inside "Project API to Proxmox VE":

- New file `internal/cloud/pve/icmp.go`: the table of ICMP type names (`ICMPTypeName`, `ICMPTypeOf`), six entries,
  each a name the lab wrote into a group and read back as a rendered rule.
- `Client.AddFirewallRule` (`internal/cloud/pve/firewall.go`) sends `icmp-type` when the rule has one. `ruleForm`,
  the shared body of group, cluster and VM rules, does not: `rebuildIsolation` posts cluster rules it read from
  Proxmox back, and their body must stay what it was. The plan asked for the key in `ruleForm` "only when set";
  one level up holds the same for a rule that was read with a type on it.
- `SecurityGroupRuleID` (`firewallsvc.go`) fingerprints the ICMP type when set; the id of a rule without one is
  unchanged. `madeOutsideAPI` counts an ICMP type only when the API cannot write it (`foreignICMPType`).
  `listedGroupRule` adds `icmp_type`, `icmp_code`, `icmp_type_name`, each only on a rule that has it.
- `sgRuleFromPayload` (`internal/platform/project/cloud_writes_pve.go`): `icmpType`, `icmpCode` (`sgICMPType`), and
  `sgProtocol`: ten protocols by name or number, stored by name; `vrrp`, `icmpv6` and `ipip` refused by name.
- A group's `description`: checked and stored on the cache row by `pveCreateSecurityGroup`; carried over a fresh
  read by `SecurityGroupSyncProvider.MergeCached` (periodic sync) and `pveCarryRowOnly` (the handler's inline sync,
  beside the volume label). Never sent to Proxmox.
- Tests: unit `TestICMPTypeNames`, `TestOnlyAGroupRuleIsWrittenWithAnICMPType`,
  `TestSecurityGroupRuleIDFingerprintsTheICMPType`, `TestListedGroupRuleICMPType`,
  `TestCarrySecurityGroupDescription`; integration `TestSecurityGroupRuleProtocolsAndICMPTypes`,
  `TestSecurityGroupICMPRuleIsListedAndEdited`, `TestSecurityGroupDescriptionSurvivesASync`, three cases in
  `TestSecurityGroupUpdateRuleRefusesARuleMadeOutside`.
- `docs/api.md`, `docs/cloud-integration.md`.

**Why:** the third change of the firewall work of v0.14.0. "Allow ping and nothing else" could not be said, tunnels
between a project's own servers needed protocols the list did not have, and a group had no text of its own. The
tables are as narrow as the lab run: a tenant's rule lands in the one firewall file every project shares, so a
form whose rendering nobody has seen is refused, not tried.

**Diagrams updated:** none; no element of C1 to C3 moves.

## 2026-11-30: security groups refuse what cannot be enforced and list rules as they are (no new element)

**What changed:** no component, container, route or relation. Four behaviours inside "Project API to Proxmox VE":

- `pve.Service.AttachSecurityGroup` (`internal/cloud/pve/firewallsvc.go`) refuses a load balancer's VM itself
  (`refuseAppliance`). Until now only the handler's `pveApplianceGuard` did.
- `pve.Service.DetachSecurityGroup` deletes the VM's rule with the digest of the list the position was read from,
  reads the list again before each further delete, and turns Proxmox's "detected modified configuration" into a
  `ConflictError` (`409`). At most 8 passes.
- `listedGroupRule`: the rule rows of `SecurityGroupSyncProvider.List` carry `action` (not ACCEPT), `enabled: false`,
  `macro`, `source_port`, `local_ip_prefix` and Proxmox's own direction word, each only when it applies. A rule
  made with `ADD_RULE` keeps its seven keys, and so do the platform's own rules but one: the rule for LoadBalancer
  Services in a Kubernetes cluster's group (`WorkerFirewall.rules`) names the MetalLB addresses as its destination,
  so that group's cache row gains `local_ip_prefix` on it at the first sync (`TestListedGroupRuleOfThePlatformGroups`).
  `madeOutsideAPI` counts a rule that is switched off, so `UPDATE_RULE` refuses to edit one.
- `sgRuleFromPayload` (`internal/platform/project/cloud_writes_pve.go`) refuses an IPv6 `remoteIpPrefix`,
  IPv4-mapped forms included, with a `400` of its own.
- Tests: unit `TestAttachSecurityGroupRefusesAnAppliance`, `TestListedGroupRule`; integration
  `TestSecurityGroupDetachSendsTheListDigest`, `TestSecurityGroupListsARuleMadeOutsideAsItIs`,
  `TestSecurityGroupRefusesAnIPv6Remote`, one more case in `TestSecurityGroupUpdateRuleRefusesARuleMadeOutside`.
- `docs/api.md`, `docs/cloud-integration.md`.

**Why:** the second change of the firewall work of v0.14.0, ahead of rules that name a group and of the outbound
switch per server. Each of the four was a place where the product's answer and Proxmox's state could differ: a
group on a VM whose rules the platform rewrites, a delete that hit the wrong rule, a DROP shown as an opening, a
stored rule for an address family no network has.

## 2026-11-30: the services sync reports a site whose firewall is not enforcing (sync job, no new element)

**What changed:** no component, container, route or relation. Component "Sync job" gains one pass per Proxmox
provider and cycle.

- `pve.Client.FirewallNotEnforcing` (`internal/cloud/pve/firewall.go`) joins the two reads Test connection already
  makes (`DatacenterFirewallEnabled`, `NodesWithoutNFTables`) into one answer: why the site does not enforce, or "".
- `syncjob.checkFirewallEnforced` (`internal/cloud/syncjob/job.go`, called from `detectProxmoxCapabilities`) stores
  it as `config.firewallEnforced {ok, reason, at}` (`externalservice.PVEFirewallEnforced`,
  `Service.SetPVEFirewallEnforced`: a partial update, as the capabilities). A change is one `ERROR` line
  (`alert=pve_firewall_not_enforced`) and one audit event (`FIREWALL_NOT_ENFORCED`, `FIREWALL_ENFORCED`); a failed
  read keeps the last state. It writes nothing to Proxmox.
- `externalServiceDto` (`internal/platform/project/clientcloud.go`) adds `firewallEnforced {ok, at}` to a Proxmox
  entry of the service list a project's console reads, without the reason.
- After the firewall spike (V9), `FirewallNotEnforcing` also reads every VM's rule list and the rules of the
  product's groups (`missingFirewallRefs`): a VM that names a group the cluster does not hold is a reason (its node
  applies no firewall change at all), a product rule that names a missing IP set is `config.firewallEnforced.warning`
  (one `WARN` line), a foreign one changes nothing. A name missing from the first list counts only if a list read
  after the rules misses it too, so a group or set made while the check reads is not reported.
- The admin console's provider page (`CloudProviderDetailPage.tsx`) shows the reason in a red row and the warning as
  a note.
- Tests: `TestFirewallNotEnforcing`, `TestFirewallMissingReferences`, `TestFirewallStateInTheServiceDTO`, integration
  `TestSyncReportsASiteWhoseFirewallIsNotEnforcing`, admin e2e `provider-connection.spec.ts`.
- `docs/api.md`, `docs/cloud-integration.md`, `docs/proxmox-permissions.md`, the admin guide "Connect a cloud".

**Why:** v0.14.0, FW2 (rule A9, the site part). The two conditions were checked once, at Test connection. With the
datacenter firewall switched off afterwards Proxmox applies no group, no address filter and no isolation rule, and
neither the operator nor a tenant was told. The state is also what a later change reads before it lets a server's
outbound traffic be filtered.

**Diagrams updated:** none; no element of C1 to C3 moves (the row "Sync job" of `c3-components.md` names the pass).

## 2026-11-30: one writer at a time for the cluster's firewall file, and its size for the operator (no new element)

**What changed:** no component or container. The relation "API to Proxmox VE" gains a rule for the cluster's firewall
file, and the admin API gains one read.

- `pve.Client.do` (`internal/cloud/pve/client.go`): every write under `/cluster/firewall/` (groups, their rules, the
  cluster's rules, IP sets, aliases, options) waits for the provider's one writer slot (`clusterFirewallLocks`, per
  endpoint list, per API process), whoever sends it: the tenant handlers, the isolation and sandbox writers, the
  worker firewall, and later the member sets. A `500` whose reason is Proxmox's own lock timeout is sent again (three
  tries, a second apart); then `pve.ErrFirewallBusy`, a `ConflictError` ("try again", `409` for a tenant). The
  security group create maps it like the other group writes (it answered `502`).
- `pve.Service.FirewallFileLines` and `GET /api/v1/admin/service/{id}/firewall-size` (`admin:service:read`): the rules
  and set entries of the whole file, read live; the admin provider page's Quota tab shows it with a warning above
  `pve.FirewallFileWarnLines` (5,000).
- `SecurityGroupSyncProvider.Group`: after a rule add, edit or delete the handler reads back that group alone.
- Tests: unit `TestClusterFirewallWritesGoOneAtATime`, `TestClusterFirewallLockTimeoutIsTriedAgain`,
  `TestFirewallFileLinesCountsTheWholeFile`; integration `TestSecurityGroupWriteMeetsAFirewallLockTimeout`,
  `TestSecurityGroupRuleWriteRereadsOnlyItsGroup`, `TestAdminFirewallFileSize`; admin mock e2e (two Quota tab tests
  in `provider-connection.spec.ts`).

**Why:** the firewall spike of v0.14.0 (V8) measured that every write and every node's cycle costs in proportion to
the file's size, and that four writers at once make Proxmox time out its lock. The per-project lock of the limits
does not keep two projects apart. The limits stay at 10 and 100.

**Diagrams updated:** none; no element of C1 to C3 moves.

## 2026-11-30: a project's security groups and rules are limited (project API, no new element)

**What changed:** no component, container or route. One relation gains a step: "Project API to Proxmox VE" for a
tenant's security group create, `ADD_RULE` and `UPDATE_RULE` now reads the project's groups and their rule lists
before the write.

- `Handler.securityGroupLimited` (`internal/platform/project/cloud_quota_pve.go`): the count
  (`pve.Service.SecurityGroupUsage`, read from Proxmox, not from the cache rows) and the write run under a PostgreSQL
  advisory lock per project and provider (`cloud.Repo.DB`, `pgdoc.WithAdvisoryLock`). Over the limit: `409`, nothing
  written. Count or lock not to be had: `503`. An edit (`UPDATE_RULE`) is allowed at the limit and refused above it.
- `ExternalService.SecurityGroupLimit` and `SecurityGroupQuotaKeys` (`internal/platform/externalservice/proxmox.go`):
  `securityGroups` and `securityGroupRules` in the project's quota and the provider's default quota, each key by
  itself, built-in 10 and 100, never unlimited. `hasPVEQuota` ignores the two keys, so a project holding only them
  keeps the provider's default for the rest. The admin quota route validates them; both admin quota forms and the
  two MCP tools name them.
- Not counted and never refused: what the platform makes through `pve.Service` (a project's `default` group, a
  cluster's `k8s-<id>` group, and their rules). A rule a tenant adds to one of those groups is counted with that
  group's rules.
- `sgText`: a group's name (64 characters) and a rule's description (255) are one line without control characters
  before they become a comment in Proxmox.
- `SecurityGroupSyncProvider.List` returns the error of a rule list it could not read. It stored the group with no
  rules.
- Tests: integration `TestSecurityGroupLimit*`, `TestSecurityGroupTextCannotBreakTheSharedFile`,
  `TestSecurityGroupSyncKeepsRulesOnAFailedRead` (PostgreSQL and a fake Proxmox); unit `TestSecurityGroupLimit`,
  `TestPVEQuotaLimits`, `TestValidateProjectQuota`.
- `docs/api.md`, `docs/cloud-integration.md`, the admin guide "Connecting a Proxmox VE Cluster".

**Why:** every project's groups and rules are kept in the one firewall file of the Proxmox cluster, and nothing
bounded what one project wrote into it. This is the first change of the firewall work of v0.14.0, ahead of rules that
name a group, which add more to that file. The limits are on by default because a limit that is off protects nobody.
The size test on the lab kept the numbers (entry above).

**Diagrams updated:** none; no element of C1 to C3 moves.

## 2026-11-30: a sandbox's outbound rules in the native API and the console (sandbox runtime, no new element)

**What changed:** no component, container or relation. One action more on an existing route, one field more on a
row, and one narrower rule in the policy the portal already writes.

- `sandbox.Network` (`internal/cloud/sandbox/network.go`) takes the native switch `allowInternet`; `NetworkFromData`
  decodes the block of a native create and of the action strictly (an unknown field is refused, and so is a rule
  `BuildEgressPolicy` would store and not render: a deny beside the allow-list mode, a domain beside a deny list);
  the stored form
  (the `proxcloud.io/network` annotation) is the SDK's, so every reader sees one shape; `View` is the row's read.
- `BuildEgressPolicy`: the rule that opens `dnsServers` for an allow list with a domain carries `toPorts` 53, UDP
  and TCP (`testdata/egress-allowlist-domain.golden.json` moved by that alone).
- Action `SET_NETWORK` on `POST /project/{id}/cloud/{resourceId}/action` (`sandboxAction`,
  `internal/platform/project/cloud_sandbox.go`), on the existing relation "Portal API to the sandbox cluster"
  (`Service.SetNetwork`, which the E2B route already used). Same permission, same refusal for a DISABLED project.
- Console: the **Outbound traffic** block, the **Outbound** column and the **Outbound rules** dialog of
  `web/client/src/pages/platform/SandboxesPage.tsx`. MCP: the `network` field of `create_sandbox`.
- Tests: `TestAllowListResolversArePort53Only`, `TestEgressPolicyGolden`, `TestNativeNetworkBlock`,
  `TestNativeNetworkOnCreateAndReplace`, `TestNativeAndSDKCreateRenderTheSamePolicy`, integration
  `TestSandboxSetNetworkAction`, `web/client/e2e/sandbox-outbound.spec.ts`.
- `docs/managed-sandbox.md` section 3.1, the console's Sandboxes guide and Sandbox API page.

**Why:** #568, plan v0.14.0, FW7 (egress filtering, the sandbox form). The rules could be set by SDK callers only; a
console user could neither ask for "no internet" nor see what a sandbox may reach. The port limit closes a door the
independent check found: an allow list that names one domain also opened the resolver's address on every port.

**Diagrams updated:** none; no element of C1 to C3 moves.

## 2026-12-03: guest tests on every pull request, disarm on `pull_request` (#643, CI only, no new element)

**What changed:** no container, component, relation or behaviour of the product.

- `.github/scripts/ci_changes.py`: on a pull request `go_guest` is set whenever `go_test` is (and for
  `docs/releases/`); the row `lb` is now the unused constant `LB_GUEST_PATHS`.
- `.github/workflows/disarm.yml`: trigger `pull_request` (`synchronize`) instead of `pull_request_target`; token
  `pull-requests: write`, no checkout, the same step.
- Tests: `test_ci_changes.py`, `test_ci_gates.py`. Docs: `docs/ci-release.md`.

**Why:** GitHub restricts `pull_request_target` on public repositories by default, so `disarm.yml` never started and
the merge queue could not be turned on. The owner accepted guest tests by path only together with the queue, so a
pull request runs them with every Go change until it is on.

**Diagrams updated:** none (no element changed).

## 2026-12-03: required test and image gates, the merge queue, guest tests by path and a nightly loop (#629, CI only, no new element)

**What changed:** no container, component, relation or behaviour of the product.

- `.github/workflows/test.yml`: triggers `merge_group` and a nightly `schedule`; `changes` has one output per job of
  the gate (`go_guest` and `go_platform` new, `rebrand_gate` the literal `'true'`, `reason`); `go-guest` runs on
  `go_guest`, with `-count` 20 and limits of 320 and 330 minutes on the schedule (1, 17 and 20 otherwise); new job
  `test-gate` (`if: always()`, needs every other job, `ci_changes.py gate`); new job `nightly-issue` (schedule only,
  `issues: write`, no checkout) opens or comments on one issue when a night is red.
- `.github/workflows/docker.yml`: trigger `merge_group`; `changes` outputs `bom_verify`, `build` (the condition of the
  build job, now read by it), `release` (a tag push, now read by the release job) and `reason`; new job
  `docker-gate`; the job `bom-verify` runs `release_policy.py nightly` on a tag, with read access to runs and
  comments.
- `.github/workflows/security-scan.yml`: trigger `merge_group`; `changes` takes the group's base and head.
- `.github/workflows/helm.yml`: the app chart publication runs `release_policy.py nightly` before the login.
- `.github/workflows/bom-verify.yml`: `--release` when the BOM's `release` is not `-dev` (a release pull request).
- `.github/workflows/disarm.yml` (new): `pull_request_target` on `synchronize`, token `pull-requests: write`, no
  checkout; disables auto-merge, dequeues and comments when the pull request is armed.
- `.github/scripts/ci_changes.py`: output `go_guest` (row `lb`, `docs/releases/`, `go.mod`/`go.sum`, every full run);
  `detect` classifies a `merge_group` by its diff and sets `go_test` and `go_guest`.
- `.github/scripts/release_policy.py`: command `nightly` (the newest completed scheduled run of `test.yml` on `main`,
  green on its first attempt, or named by a `triage-verdict:` line of an owner, member or collaborator).
- Tests: `test_ci_gates.py` (new: gate `needs` and outputs, merge queue triggers and what a queue run cannot reach,
  disarm, the `--release` switch), `test_ci_changes.py`, `test_go_test_split.py`, `test_release_policy.py`.
- `docs/ci-release.md` ("The merge flow", "The nightly run", the required checks), `docs/release-readiness.md`,
  `CONTRIBUTING.md`.

**Why:** the agents waited for CI before every merge and for `main`'s run after it, and auto-merge (on for the
repository) merged with `test` red because only `security-gate` was required. Required gates make GitHub enforce
"every job green" for everyone; the queue tests the tree that lands, so no step merges `main` in or waits for `main`
after a merge. The guest tests on every pull request were a free loop that caught a 1-in-20 race; the nightly loop
of a named size, with a tag that waits for it, replaces it. The disarm workflow exists because GitHub keeps
auto-merge armed after a push by anyone with write access.

**Diagrams updated:** none (no element changed).

## 2026-12-03: the Go tests of CI run in parallel jobs (#623, CI only, no new element)

**What changed:** no container, component, relation or behaviour of the product.

- `.github/workflows/test.yml`: `go-test` keeps `gofmt`, the unit tests, the Compose install test, the prepull
  policy module and the integration tests of `test/integration` that start no guest (with `cmd/api`). New job
  `go-guest`: the nine real-guest load balancer tests in a matrix of three shards (`udp-stop-start`: `-run
  '^TestLB.*UDPStopStart'`; `udp`: `-run '^TestLB.*UDP' -skip 'UDPStopStart'`; `other`: `-run '^TestLB' -skip
  'UDP'`), each with its list of expected tests, `-count=1`, `LB_UDP_REQUIRE_IPVS=1` and a `modprobe ip_vs` that
  fails the job; the four guest images are built in each shard and only `other` writes their cache on `main`. New
  job `go-platform`: the three commands of `internal/platform/project` and `admin`, unchanged. Every job has
  `timeout-minutes` of 20 or less; the long Go commands stop at `-timeout 17m`. A `concurrency` group per pull
  request with `cancel-in-progress` for `pull_request` only; any other run is a group of its own.
- `.github/workflows/docker.yml`: the same `concurrency` group.
- `test/integration/lb_{appliance,guest,keepalived,lone,tls,udp,udp_before_listener,udp_changes,udp_stop_start}_test.go`:
  build constraint `integration && guest`; `lb_guest_test.go` holds the guests' helpers and no test.
- `.github/scripts/go_test_report.py` (new): reads `go test -json`, prints a failed test with its output when it
  ends, the package lines, the 20 slowest tests by wall time and the passed tests and skipped tests and subtests;
  exits 1 on a failure, when no test passed, or when a test of `--expect` did not pass or a subtest of it skipped.
- `.github/scripts/tests/test_go_test_split.py` (new, job `installer`): guest files hold only `TestLB` tests and sit
  in `test/integration`; every guest test matches exactly one shard and is on that shard's list; `go-guest` requires
  IPVS; every `go test` goes through the report script under `pipefail`; budgets; cancel only on pull requests; the
  report script's failures.
- `Makefile` (`test-integration` with `-tags=integration,guest`), `CONTRIBUTING.md`, `README.md`,
  `docs/ci-release.md` ("The Go test jobs").

**Why:** a pull request round waited about 41 minutes for one job, 30 of them nine tests that ran one after the other;
three jobs side by side bring a round to the longest of them. The guards are there because a split can make a job
green with nothing tested: a `-run` / `-skip` pair that matches nothing passes with "no tests to run", and the UDP
tests skipped when the runner had no IPVS (the old step only warned). The 20-minute budget stops the suite from
growing back unnoticed; it is met by another shard, never by fewer cycles of a race test (the 120 cycles of
`TestLBApplianceUDPStopStart` are the evidence for the fix of #477). Superseded pull request runs held runners that
the five parallel jobs now need.

**Diagrams updated:** none (no element changed).

## 2026-12-02: a server rebuild holds the project's lease (#616, refs #595, no new element)

**What changed:** no container, component or relation. `pve.Service.RebuildServer` (`internal/cloud/pve/write.go`)
takes the project's holder lease (`beginHolders`) at its start, as `ResizeServer` does, and releases it after the
donor VM is destroyed. After the donor clone it reads the server's config again and answers `409` (donor destroyed,
nothing changed on the server) when the SMBIOS UUID or the `pc-c-` created stamp differs from the config read at
the start.

**Why:** a server delete (`RetireServer`, under the same lease) could run during the donor clone, which takes
minutes. PVE could then give the freed vmid to a new VM, possibly another project's, and the rebuild's stop, detach,
disk move and unused-disk delete acted on that VM: its boot disk destroyed, the VM left stopped.

**Diagrams updated:** `c4-code.md`, the volume safety table: a row for `RebuildServer`.

## 2026-12-02: an organization re-pointed at another billing profile settles its projects (#609, no new element)

**What changed:** no container, component or relation. Inside `billingjob` the settlement of a project move
(`MoveProject`) became `settleMove`, and `MoveOrganization` runs it for every project of an organization with no
profile of its own, in the transaction of the organization's write. `project.Handler.MoveOrganizationBilling` applies
the hold of a project move to each of them first (onto a `NEW` or `SUSPENDED` profile, or none: `409` while one holds
anything billable, an `ENABLED` one holding nothing is disabled in the write). The operator's
`PUT /api/v1/admin/organizations/{id}` (`admin/organization.go`) and the Admin API's
`PUT /admin-api/v1/organizations/{id}` (`adminapi/organizations.go`) write `billingProfileId` through it, and so does
the Admin API's `POST /admin-api/v1/billing_profiles` (`adminapi/billingprofiles.go`) when it re-points an organization
that exists at the profile it makes (a refusal removes that profile again); `cmd/api/main.go` wires it, with the charge
job's move under native billing only, as for a project. `MoveOrganization` lists the projects before the write, as
`MoveProject` reads its project, so a project the hold disables is still charged up to the move on the profile left.

**Why:** both handlers re-pointed `organization.billingProfileId` with a plain write. That moves every org-paid project
without going through the charge job: the profile joined opened each item at the start of the month (or the
resource's creation) and billed the month to date a second time, and the profile left never billed the hour in
progress. Reproduced with the integration fixture: profile A billed hours 8 and 9, the organization moved to B at
10:20, and after the 11:00 pass A had billed 2 hours and B 3 (hours 8 and 9 again).

**Diagrams updated:** `c4-code.md`, the billing job table: a row for `MoveProject`, `MoveOrganization` and
`settleMove`.

## 2026-12-02: the customer console sends an Idempotency-Key with a server create (#607, closes #594, no new element)

**What changed:** no container, component or relation. In the key flow "create server" the call of `web/client`
(`CreateServerPage.tsx`) now carries an `Idempotency-Key`: one per submission, kept with the JSON of the body it was
sent with, reused while the form is unchanged and replaced when the form changes or a create succeeds. The key comes
from `crypto.randomUUID`, or from `crypto.getRandomValues` where the console has no secure context (plain HTTP with
`PROXCLOUD_ALLOW_INSECURE_AUTH=true`). A `409` with `Retry-After` (the key's first request still runs) takes the
console to Servers instead of an error; a replay is a success. `ApiError` (`lib/api.ts`) keeps the answer's headers
so the page can read `Retry-After`, and the API's CORS middleware (`internal/server/server.go`) names `Retry-After`
and `Idempotency-Replayed` in `Access-Control-Expose-Headers`: the console runs on another host than the API, and
without it the browser hides `Retry-After` from the page.

**Why:** a server create runs inside its request (about 40 s on the lab, up to 15 minutes). A proxy or browser
timeout showed an error while the build went on, and pressing Create again built and billed a second server. The API
side of the key shipped in the entry of 2026-12-01 below; the console did not send it.

**Diagrams updated:** `c4-code.md`, Sequence (a) create server: the first call names the key, and the two answers
of a key already seen (`409` while it runs, the replay once it succeeded).

## 2026-12-02: the platform BOM pins sandbox chart 0.2.2 (no new element)

**What changed:** no component, container, route or relation. The component `sandbox` of the platform BOM
(`deploy/platform/platform-bom.yaml`) moves from chart `proxcloud-sandbox` 0.2.1 to 0.2.2, by the digest its tag
`proxcloud-sandbox-v0.2.2` published (`sha256:7888b58a...4993a`), with `upgradeFrom: ["0.1.0", "0.2.1"]`. A
platform of 0.12.0 moves 0.1.0 to 0.2.2 as before; a platform of the candidate 0.13.0-rc.1 moves 0.2.1 to 0.2.2,
which changes the image of sandbox-proxy and nothing else, so its replicas (which drain) are replaced once.

**Why:** the entry below reaches a platform only through the BOM. Without 0.2.1 in `upgradeFrom` the upgrade of a
site that installed 0.13.0-rc.1 would be refused at the sandbox row.

**Diagrams updated:** `c2-containers.md`: the sandbox chart's label (0.2.2, pinned by the BOM) and row (0.2.1 pinned
by 0.13.0-rc.1, 0.2.2 published and pinned from 0.13.0).

## 2026-12-02: chart `proxcloud-sandbox` 0.2.2 pins the proxy build that holds a restarting instance's requests (no new element)

**What changed:** no component, container, route or relation. `images.proxy` of chart `proxcloud-sandbox`
(`values.yaml`, the four goldens) moves from the build of `main` `6948c22a` to the build of `main` `72b8c7a8`
(`dev-72b8c7a`, by digest), and the chart's version from 0.2.1 to 0.2.2. Nothing else of the chart changes. 0.2.2
is not published, and the platform BOM still pins 0.2.1.

**Why:** the entry below ("sandbox-proxy holds a request while a function's only instance restarts") reaches a site
only through the image the chart pins. 0.2.1 is published, so the new pin takes a new chart version.

**Diagrams updated:** `c2-containers.md`, the sandbox chart row (0.2.2 not published yet). The C2 chart label still
names 0.2.1, the version the BOM pins.

## 2026-12-02: the tests of the load balancer's own install need no mirror (#605, test harness, no new element)

**What changed:** no container, component, relation or behaviour of the product.

- `test/integration/images/{debian-trixie,ubuntu-26.04}.Dockerfile`: a second target, `install`, from the same
  pinned base: systemd, procps and sshd installed; HAProxy, socat, keepalived, iproute2 and nftables downloaded into
  apt's cache and not installed, with the package lists kept and `docker-clean` removed (it empties the cache at
  every `apt-get update`). The default target is unchanged.
- `test/integration/lb_guest_test.go`: `lbInstallGuest` takes the image from `LB_TEST_INSTALL_IMAGE_DEBIAN` /
  `LB_TEST_INSTALL_IMAGE_UBUNTU`, the plain image when unset; the failures of an install that needs the mirror say
  `package mirror`.
- `test/integration/lb_appliance_test.go`: `TestLBApplianceServesWhatIsRecorded` and
  `TestLBSingleApplianceInstalls` run on that image. The pair test no longer runs `apt-get install openssh-server`
  itself (sshd is in the image; `lbInit` installs it on the plain one) and fails when the image already has what
  the pair's install line installs. The single appliance's test no longer asks the mirror probe to say nothing
  after an install, only that every error it reports be a fetch from the mirror.
- `.github/workflows/test.yml` (`go-test`): builds the two `install` images (scopes `lb-test-install-*`, written by
  `main` only) and names them to the integration step. `docs/ci-release.md`, `CONTRIBUTING.md`.

**Why:** CI run 46674480287 (v0.13.0-rc.2 preparation): during an outage of Ubuntu's archive the pair test's own
`apt-get`, its output thrown away, installed nothing, and the test failed with `Unit ssh.service not found`, a
mirror outage read as a test failure. The product's install lines stay the subject of the two tests and still run
`apt-get` in the guest; when the mirror does not answer, apt takes the packages from the image.

**Diagrams updated:** none. C2's CI row names `test.yml` and no image of it.

## 2026-12-01: a function's wake does not wait for the release gates; a floor's lowering dates the idle stop (no new element)

**What changed:** no container, component or relation. Inside the portal's function rows: the wake route's usage
gate answers from an expired release-gate verdict that held and checks the gates again in a goroutine of the same
API process (`wakeReleaseGate`, one check per provider, bounded at 30 s); every other caller still waits for a fresh
verdict. The function record gains `floorLoweredAt`, written by the tenant's `PATCH` that lowers `minInstances` and
by the operator's save of a sandbox provider that lowers its floor (the admin handler calls the project handler's
`LowerFunctionFloors` after the save is stored, wired in `cmd/api`); the reaper never dates an idle stop before it.

**Why:** the v0.13.0-rc.1 drill's F2-a (every wake after an idle minute ran the gates on the request: 1.85 s of a
6.9 s cold start) and F2-b (a function its floor held was recorded as stopped at its last activity plus its idle
time once the floor was lowered, 40 minutes before the instance stopped).

**Diagrams updated:** `c3-components.md`, the "Functions, portal side" row (the wake's gate, the reaper's date);
`c4-code.md`, C4.5's usage-gate table (`wakeReleaseGate`). No element or relation is added.

## 2026-12-01: sandbox-proxy holds a request while a function's only instance restarts (no new element)

**What changed:** no container, component or relation. Inside `sandbox-proxy`'s function mode (C3, the sandbox
proxy row) a request whose dial to an instance is refused still goes to another listed instance at once, once;
otherwise it now waits as a request for a start does, in a place within the held bounds (100 per function, 1000 per
replica) and the 50 s wait, and dials the instance again every 100 ms, instead of answering `502`. The proxy's reads
of the cluster are unchanged (one pod list after a request's first refusal, none per later dial).

**Why:** the v0.13.0-rc.1 drill's F3-a: after a single-instance function's process died, every request of the next
1.3 s got `502`, because the one retry dialed the same address the cluster still listed as ready.

**Diagrams updated:** `c3-components.md`, the sandbox proxy row (the refused-dial hold). No element or relation is
added. The change reaches a site with the chart `proxcloud-sandbox` that pins the proxy build carrying it (0.2.2).

## 2026-12-01: request limits, idempotent creates and an ordered shutdown in the API (one component row)

**What changed:** no container and no relation. The API router's chain gains a body cap before authentication and
a per-principal rate limit for mutating requests after it (`internal/server/limits.go`); a cloud create takes an
`Idempotency-Key` (a new collection, `cloudIdempotency`, in the same PostgreSQL). The process stops in order:
readiness down, a delay, then one budget in which the listeners drain and the scheduler stops, the management
listener last. A scheduled job's run has a deadline (its lock's ceiling less a margin) and ends with the process;
the locks' clock is the database's. The primary pool has explicit bounds. An object download is streamed.

**Why:** the provisioning audit's findings H2, H3, M3, M4, M5, M6 and L4: creates were not safe to retry, bodies
and write rates had no bound, a stopping pod cut creates after 15 seconds while still ready, and a scheduled job
ran without a deadline under a lock that could run out.

**Diagrams updated:** `c3-components.md`, C3a: the row "Request limits" in the component table. No diagram element
or relation is added: the limits are steps of the existing path from the request to `Enforce` and the handlers.

## 2026-12-01: a server create that does not finish leaves no server (no new element)

**What changed:** no container, component or relation. The create-server flow changes inside `pve.Service`, the
project handlers and the services sync: the clone is made under a build name (`pc-build-<unix>-<nonce>`) and gets
its own name in the last config write before the start; while it has the build name the sync writes no row for it,
`ResolveVM` refuses it, and `RemoveStaleBuilds` (services sync, per project) destroys it after 25 minutes and frees
its address. The quota gate of a create becomes a reservation under a per-project advisory lock (a new collection,
`pveQuotaReservation`, in the same PostgreSQL). A pool VM without the `proxcloud` tag gets a row only if it already
has one. `WaitTask` retries a status poll that failed in passing, and a clone whose wait fails is rolled back.

**Why:** the provisioning audit's findings C1, C2, H1 and M2: a create runs inside one API request, and one that a
pod restart interrupted left a half-built VM that the sync adopted as a billable, startable server; parallel
creates all passed the same quota. This is containment; a durable create job is a later change.

**Diagrams updated:** `c4-code.md`, sequence (a) create server: the reservation, the build name, the clone's
rollback, the grow that fails the create, the naming step, the reservation's release and the sync's sweep. No element
or relation is added.

## 2026-12-01: every stop of a function's start that never served is void (no new element)

**What changed:** no container, component or relation. Inside the functions component (C3, portal side) the rule
that a running interval without `readyAt` ends as void moved from two callers (the deploy sync, a failed first
deployment) to the one writer of the instance count (`writeInstances`), so it holds for the reaper's idle stop, a
suspend, a delete and a project's deletion too. The stop paths call the cluster's read of a Deployment one more time
(`stampIfServing`, before the instances are taken down) when nobody has stamped the interval yet: the existing
relation of the portal's sandbox identity to the function namespace, a read.

**Why:** the v0.13.0-rc.1 drill's must-fix F4-a: a start that could not be placed, woken by a single caller just after
the sync's run at second 20, idled out and was stopped by the reaper before the sync's second look, and that stop was
billed (two minutes each, 6 of 12 runs). Rule K20 of the functions plan: a start that never served bills nothing.

**Diagrams updated:** `c3-components.md`, the functions row (the void rule and `stampIfServing`). No element or
relation is added.

## 2026-11-30: the platform BOM pins the sandbox chart with the function objects (no new element)

**What changed:** no container, component or relation. The platform bill of materials
(`deploy/platform/platform-bom.yaml`) moves the component `sandbox` from chart `proxcloud-sandbox` 0.1.0 to 0.2.1,
with `upgradeFrom: ["0.1.0"]`. With it the relations this log already describes for functions can exist on a site:
`sandbox-proxy` calling the API's function routes with the function wake token, and the portal's sandbox identity
writing in `fn-*` namespaces. They exist only on a platform whose install settings tick functions (placement
`shared` only) and whose sandbox provider then switches its functions block on; the upgrade that moves the chart
creates none of them and replaces `sandbox-proxy`'s replicas once.

**Why:** PR C1 of the v0.13.0 plan, the switch: every part of functions was merged dark behind this pin. The chart is
0.2.1 and not 0.2.0 because the lab spike found that every rollout of the proxy cut every open stream (S1-a); 0.2.1
drains.

**Diagrams updated:** `c2-containers.md`: the label of the chart `proxcloud-sandbox` ("0.2.1, pinned by the BOM"),
the chart's row in the container table (which version the BOM pins), the row of `sandbox-proxy` to the function
routes (a platform run mints the token once the settings tick functions), and the row of the portal's sandbox
identity in a function namespace, from Planned to Implemented (not run on a lab). No element or relation is added.

## 2026-11-30: functions in the operator console (web/admin, no new element)

**What changed:** no container, component or relation. The operator console (`web/admin`) gains the Functions box
under Sandboxes in the managed-services settings (shared placement only), a Functions group on the sandbox provider's
page, the function gates apart from the release gates, and a project's function quota. It calls routes the API
already has: `PUT /admin/platform/installations/{id}` (`spec.sandbox.functions`), `PUT /admin/service/{id}`
(`config.sandbox.functions`), `POST /admin/service/{id}/sandbox/release-check`, `GET
/admin/platform/installations/{id}` (read by the provider page for `status.sandbox.functions`) and `PUT
/admin/project/{id}/function-quota`.

**Why:** PR B5 (#511) of the v0.13.0 plan: the operator needs these three places to run functions. Its texts follow
the API on `main` (#512, #518): sandboxes off with function records allowed, the portal URL rule, the refusal codes
`functions_block_on` and `functions_exist`, the gate row names, and functions refused with placement `separate`.

**Diagrams updated:** none (no element or relation changes).

## 2026-11-30: an off of shared deletes the projects' function namespaces (platform runs, no new element)

**What changed:** no new container, component or relation. Component "Platform runs":
`sandboxProjectNamespacesGone` (`internal/platformlife/sandbox_off.go`) deletes, in an off of placement `shared`,
the provider's `fn-<project>` namespaces beside its `sb-<project>` ones, on the relation it already used (the
platform's own identity to the platform cluster), selected by the same labels and the name rule.

**Why:** fix P2 of the v0.13.0 plan. The function namespaces were left on the platform cluster after the off, and
with functions off the sandbox chart's policy refuses the portal's identity any write in `fn-*`, so nothing could
remove them later. The order "end every running interval, then delete" is unchanged.

**Diagrams updated:** none (no element or relation changes).

## 2026-11-30: a suspended function is not deployed, a rollback and the function quota are bounded (functions, no new element)

**What changed:** no component, container, route or relation.

- `Handler.startDeployment` (`internal/platform/project/cloud_function_deploy.go`): the rollout claim also requires
  the record not suspended; a lost claim on a suspended function is `errFunctionSuspended` (`409`). A deploying
  `PATCH` and a rollback of a suspended function are refused there.
- `Handler.functionAction` (`internal/platform/project/cloud_function.go`): a suspend writes its record only while
  no rollout is claimed (`deployingId` absent in the write's filter).
- `Handler.functionRollback`: the deployment's size is checked against the provider's limits of today with
  `function.CheckSize` (`internal/cloud/function/function.go`, split out of `Spec.Validate`).
- `sandbox.MaxFunctionQuota` (`internal/cloud/sandbox/config.go`) caps each number of a function quota:
  `normalizeFunctionQuota` (`internal/platform/admin/projectquota.go`) refuses a project's above it (`400`), and
  `FunctionsConfig.Validate` a provider's `projectQuota` above it.
- Tests: `TestFunctionSuspendedDeploysNothing`, `TestFunctionRollbackHeldToTodaysLimits` (integration),
  `TestFunctionHTTPError`, `TestNormalizeFunctionQuota`, `TestFunctionsConfig`.
- `docs/managed-functions.md` (the route table, rollback, Quota), `docs/api.md` (function quota).

**Why:** findings F1, F3 and F4 of the review of #513. A rollout at zero instances finishes at once, so a deployment or
rollback of a suspended function became the serving one without running. The guard sits in the claim that every
rollout takes, and the suspend's write takes the same record condition from the other side, so the two never cross.
A rollback skipped the per-function size check an update makes. A quota of more than about 9.2e15 vCPUs overflowed
the quota check.

**Diagrams updated:** none (no element of C1 to C3 moves).

## 2026-11-30: only a platform run stores a function wake token (admin API, no new element)

**What changed:** no component, container, route or relation.

- `createExternalService` and `applyServiceConnectionBody` (`internal/platform/admin/externalservicemut.go`) refuse a
  `secret` carrying `functionWakeToken` (`platformOnlySecretErr`, `400`) before anything is merged or written. The
  relation "Platform run to the provider rows" (`admin.PlatformFunctionWakeToken`) is now the only writer of the key.
- Tests: `TestProviderAPIRefusesTheFunctionWakeToken`, integration `TestAdminFunctionGate`.
- `docs/api.md`, `docs/managed-services.md`.

**Why:** finding 7 of the review of #518 (plan v0.13.0, P7). A token written by hand onto a sandbox provider whose
chart has no function objects let a proxy that holds it report and open the functions gate. With the decision that
the token is minted once and replaced only by `rotateFunctionWakeToken`, the operator's way to a new token is that
apply.

**Diagrams updated:** none; no element of C1 to C3 moves.

## 2026-11-30: chart `proxcloud-sandbox` 0.2.1 pins a proxy image that drains (sandbox runtime, no new element)

**What changed:** no component, container, route or relation. `images.proxy` of chart `proxcloud-sandbox` 0.2.1
(`values.yaml`, the four goldens) moves from the build of `main` `fd0afa97` to the build of `main` `6948c22a`
(`dev-6948c22`, by digest), the first that reads `DRAIN_TIMEOUT`. The chart's version stays 0.2.1, which is not
published.

**Why:** the entry "sandbox-proxy drains when it stops" below left the pin for a follow-up: the build of the change
did not exist while the change was in review. With the old image the chart's `DRAIN_TIMEOUT=120s` was ignored (a
20 s drain, a WebSocket cut at the SIGTERM), so the tag `proxcloud-sandbox-v0.2.1` waited for this.

**Diagrams updated:** none (C2's chart label already says 0.2.1).

## 2026-11-30: PR #512, a platform run builds the function side of its sandboxes (off: no BOM pins the chart)

**What changed:** no new container or component. Components "Platform installations" and "Platform runs" gain
`internal/platformlife/sandbox_functions.go` (new):

- `spec.sandbox.functions {enabled, portalURL, portalCA}` and `status.sandbox.functions {portalURL, portalCA,
  tokenVersion}` (`portalCA` as its sha256)
  on the installation; `functionWake {token, version}` in `platformSecret`, the token sealed.
- Platform run to the cluster that runs the sandbox chart: one more Secret, `sandbox-system/sandbox-proxy-wake`
  (the functions' wake token), written before the chart's values carry `functions`, and deleted when functions are
  switched off.
- Platform run to the provider rows: `secret.functionWakeToken` of the sandbox provider
  (`admin.PlatformFunctionWakeToken`, through `Runner.FunctionWakeToken`), and with placement `separate`
  `config.sandbox.portal {address, port}` of the Proxmox provider, which the provider sync already reads for the
  fence and the isolation rules.
- Platform run to the functions API, two calls behind `Runner.FunctionsExist` and `Runner.EndFunctions` (whether the
  sandbox provider holds a function record; end every running interval in the records before a cluster is
  deleted), wired to the project handler's `FunctionsExist` and `EndFunctions` in `cmd/api` (`wireFunctionRecords`).
  The admin handler gets the same read for the save of functions off, and `ForgetFunctionTokens` after a run
  stored a token.
- Platform run and save to the sandbox provider row: a read of `config.sandbox.functions.enabled`; functions off
  is refused while it is on.
- Check and save to the portal's own API address: one TLS connection to `portalURL` (Check row
  `functions-portal`), which verifies the certificate as sandbox-proxy would.
- `plan.go`: the row of a feature component's chart move is made per installation (`featureRows`), and the plan of
  the settings gains the row `sandbox-functions` (on, off, another portal URL, another portalCA).
- Run start: `rotateFunctionWakeToken` on `POST …/runs` (`Run.RotateFunctionWake`); without it an apply keeps the
  token, so the proxy is not replaced.

**Why:** functions run on the sandbox machines behind sandbox-proxy, which must reach the portal with a token of its
own to wake a function and to report activity. On the managed platform nothing wrote a wake URL, a token or a path
through the fence. The token is a second one because the sandbox wake token staying empty is what keeps autoResume
refused there. The functions spike (2026-11-29) added three: every replacement of a proxy replica cut every open
stream (S1-a), so the token is minted once and replaced only on request; a portal whose certificate the proxy
cannot verify, as compose TLS mode `internal` before its site CA (S0-a, #559), is refused at the save and in the
Check; and placement `separate` could not be built on the lab, so v0.13.0 offers functions with `shared` only.

**Diagrams updated:** none (no element of C1 to C3 is added; the relations above are between existing elements).
`c3-components.md`: the file lists of the two components.

## 2026-11-30: Compose TLS mode `internal` serves a certificate of the site's own CA (deployment, no new element)

**What changed:** no container, component or relation. In the one-host Compose install (`deploy/compose`), TLS
mode `internal`:

- `proxcloud-up.sh` makes a CA for the site once (`portal-ca.crt`, `portal-ca.key`, mode 600 next to `.env`, never
  mounted) and issues Traefik's certificate for the four hostnames from it (`traefik-tls/portal.pem`), again only
  when it is missing, names other hostnames, does not verify against the CA or ends within 90 days; `backup`
  copies the CA.
- `traefik-internal` reads that certificate as its default through a file provider (`traefik-internal.yaml`,
  `./traefik-tls` read-only), and carries its fingerprint as a label (`PORTAL_CERT_SHA256` in `.env`), so a new
  certificate recreates it. It no longer mounts the ACME volume. The ACME modes are unchanged.
- Tests: `deploy/tests/test_compose_production.py` (the CA and the certificate across install, upgrade, backup,
  a hostname change and a near end; the Compose model of each mode; `openssl` required by `internal` only).

**Why:** spike S5, finding S0-a. Traefik's own certificate named none of the hostnames and changed after restarts,
so no portal CA could let the sandbox proxy verify the portal, and browsers had to accept each new one. What a
client trusts is now one file that stays.

**Diagrams updated:** none (no element of C1 to C3 moves; the sentence on the Compose install in
`c2-containers.md` stays true).

## 2026-11-30: a start still pulling its image is left to finish (functions, no new element)

**What changed:** no component, container, route or relation.

- `Handler.settleReadiness` (`internal/platform/project/cloud_function_deploy.go`): before it ends a running
  interval that has had no ready instance on two runs, it asks the cluster for the function's status (one more
  `get deployments` and `list pods`, rights the portal identity already uses, only for a function about to be
  ended). While the status reason is `pulling the image and starting the container`, the interval is left until
  `functionRolloutBound` (130 s) after the newest such pod was made.
- `function.Status` (`internal/cloud/function/service.go`) gains `StartingSince` (not marshalled), read from the
  pods' `creationTimestamp` by `podReason`.
- Tests: `TestFunctionStartStillPullingIsNotEndedEarly` (integration, a clock of the test's),
  `TestStatusSaysSinceWhenAnInstanceIsStarting`.
- `docs/managed-functions.md` ("A start that never serves"), `web/client/src/docs/content/guides/functions.md`.

**Why:** finding 1 of the review of #518 (plan v0.13.0, P8, written as a defensive fix: the spike's PULL item did
not run). A wake onto a machine without the image was ended 60 to 120 s after it began, while a pull can take
127 s, and the next request started it over. The bound is the one a rollout gives an instance, since an image that
deployed was pulled within it.

**Diagrams updated:** `c3-components.md`, the "Functions, portal side" row (`functionDeploySync`'s sentence); no
element of C1 to C3 moves.

## 2026-11-30: sandbox-proxy drains when it stops (sandbox runtime, no new element)

**What changed:** no component, container, route or relation.

- `cmd/sandbox-proxy` `serve`: on SIGTERM it closes the listener and waits up to `DRAIN_TIMEOUT` (`drainFor`, 20 s
  when unset) for the requests in flight, counted by `counted` so that an upgraded connection (a WebSocket) is waited
  for too (`stopServing`); before, a fixed 20 s for `http.Server.Shutdown`, which waits for neither.
- Chart `proxcloud-sandbox` 0.2.1 (`templates/proxy.yaml`) and `deploy/sandbox-cluster/sandbox-proxy.yaml`: the proxy
  container's `preStop` sleep of 5 s, `DRAIN_TIMEOUT=120s`, `terminationGracePeriodSeconds: 135`.
- Tests: `TestStopServingWaitsForStreamsAndWebSockets`, `TestStopServingEndsAtTheDeadline`, `TestDrainFor`,
  `TestSandboxProxyDrains`; the goldens and `TestSandboxChartWithoutFunctionsIsChart010` allow the three lines.
- `docs/managed-sandbox.md` §4.1, `docs/managed-functions.md` (known limits); C2's chart label says 0.2.1, and its
  chart row (which still said 0.1.0 was not published) lists 0.1.0 and 0.2.0 as published and 0.2.1 as not yet.

**Why:** spike S1-a of v0.13.0. Every rollout of the proxy cut every open sandbox stream 20 s after the SIGTERM and
refused new connections for up to a second, because the listener closed while the pod was still an endpoint and the
wait ended at 20 s. A stream still open 120 s after the SIGTERM is still cut. The chart's proxy image reads
`DRAIN_TIMEOUT` only once its pin moves to a build of this change, before the tag `proxcloud-sandbox-v0.2.1`.

**Diagrams updated:** C2 (the chart's version in the CI and artifacts view).

## 2026-11-30: the function namespace sweep and a create are serialized (functions, no new element)

**What changed:** no component, container, route or relation.

- `Handler.sweepNamespaces` (`internal/platform/project/cloud_function_deploy.go`): each namespace is decided and
  deleted in a PostgreSQL transaction holding the advisory lock `function-quota:<project>`.
- `Handler.functionCreate` (`internal/platform/project/cloud_function.go`): the namespace and its quota are made
  inside the transaction that checks the quota and writes the host, the record and the row, under that same lock
  (taken by `reserveFunction`); the separate quota check before the namespace is gone.
- `function.Service.EnsureNamespace` (`internal/cloud/function/service.go`): reads the namespace first and, while it
  carries a `deletionTimestamp`, waits (1 s steps, 30 s at most) before applying it. One more `get namespaces` per
  call, a right the portal identity already uses for `DeleteNamespace`.
- Tests: `TestFunctionSweepAndCreateCross` (integration), `TestEnsureNamespaceWaitsForADeleteToFinish`;
  `TestFunctionQuota`'s concurrent creates now expect only the two that fit to reach the cluster.
- `docs/managed-functions.md` (`functionDeploySync`).

**Why:** finding 4 of the review of #518. The sweep's "no record, so delete" and a create's "namespace, then record"
could cross: the create failed at its Deployment, or lost it with the namespace after answering 200. A rule by the
namespace's age cannot close it (the race needs a namespace older than the 10-minute rule), so the two now share the
project's lock, and a create that follows a delete waits for the namespace to be gone instead of writing into one
that is being terminated. The cost: a create holds that lock, and a transaction, through its namespace calls.

**Diagrams updated:** none (no element of C1 to C3 moves).

## 2026-11-30: the function meter (v0.13.0, nothing to charge until functions can be switched on)

**What changed**

- Component C3c **Metering and billing** gains a billing resource provider, `FunctionProvider`
  (`internal/cloud/billingresource/function.go`), type `function` in `Catalog()` and in the charge job's registry
  (`cmd/api/main.go`). It reads the `FUNCTION` cloud row the portal's functions component writes
  (`functionRowData`: counts, size, `runningSince`, `readyAt`, `stoppedAt`, `endedIntervals`) and is the first
  user of the engine's running-intervals fields: `chargeFrom`, `variableRate`, and each ended interval as an
  `earlierInterval` resource; not eligible while a start has not served; nothing for an interval that ended
  before the bill's cycle.
- **A new relation: the charge reads a sandbox provider's meter heartbeat.** `Service.billingResources`
  (`internal/platform/billingjob/billingjob.go`) writes off the `function` resources of a sandbox provider whose
  `meterState.lastOkAt`, stamped by `functionDeploySync`, is older than `cloud.MeterStaleAfter`. Until now only
  Proxmox providers' heartbeats were read.
- **The month-end forecast** (`billingjob/forecast.go`) passes `chargeFrom` and `variableRate` on, skips earlier
  intervals, and ends a running function at the end of its idle time, read from its record in `functions` and
  the provider's functions block (the reaper's rule, `function.EffectiveFloor`).
- **The seed** (`deploy/seed/price-plan-seed.json`) has the rule `function: CPU + RAM per minute` (vcpus 0.00142,
  ram_gb 0.00018), and `seed-operator.py` writes `function` rules.

**Why**

Plan v0.13.0, B3: functions bill per minute while instances run, on one item per function, with the money rules
of the plan's check (K20 a start that never served, K21c a cluster nobody sees, K24 deletion, K27 forecast and
invoice line) at the price the owner decided on 2026-11-28.

**Diagrams**

- `c3-components.md` C3c: the rows "Staleness policy" and "Billing resources" name the function provider and the
  sandbox provider's heartbeat. C3e: the rows "Functions, cluster side" and "Functions, portal side" no longer say
  that billing is not built.
- `c4-code.md` C4.4: the registry row names `function`, and a row for `FunctionProvider`. No diagram changes:
  the provider sits in the existing "billingresource providers" and "billingresource registry" nodes.

## 2026-11-30: functions are off under the external billing provider (#552, finding 5 of the review of #518, no new element)

**What changed:** no component, container, route, job or relation.

- `internal/platform/project/cloud_function.go`: `functionsOffered` becomes a method of the handler and also answers
  false while billing is the external provider, which `SetFunctionBillingExternal` sets (`cmd/api/main.go`, from
  `PROXCLOUD_BILLING_PROVIDER`). Its callers are unchanged in what they do with the answer: the routes (`functionCaller`,
  `functionOf`), the wake, scaling on load, the reaper, the deploy sync's restore and the quota answer.
- `internal/platform/project/clientcloud.go`: `projectServices` drops the functions block under it, so the console's
  menu entry hides with the routes.
- Tests: `TestFunctionOffStopsEverything`, `TestFunctionOffRule`, `TestFunctionSyncRestoresAndSweeps`,
  `TestFunctionQuota` (`-tags=integration`).
- `docs/managed-functions.md` (the off table, the switching-on list), [c3-components.md](c3-components.md) (C3e: the
  off rule).

**Why:** the provider save refuses the functions block under the external billing provider, which is not sent a
function's running intervals and would bill its idle time. A portal switched to it while a block was on kept its
functions running until the provider was saved again. Making the external provider a state of the existing off rule
puts the stop in the one predicate every function path already asks, so the reaper, the wake and the routes cannot
disagree about it.

**Diagrams updated:** none (no element of C1 to C4 moves). [c3-components.md](c3-components.md): the C3e row's off
rule.

## 2026-11-30: the rollout poller of a function is handed its period and bound (#554, test harness, no new element)

**What changed:** no component, container, route or relation.

- `startDeployment` (`internal/platform/project/cloud_function_deploy.go`) reads `functionPollEvery` and
  `rolloutTime(functionRolloutBound, instances)` where it starts the poller, in the request's goroutine, and passes
  them to `watchDeployment(fs, dep, bound, period)`. The poller reads no package variable. The values are the same.
- `.github/workflows/test.yml`: the function integration line runs with `-race`. `docs/testing.md` lists it.

**Why:** the tests set and restore those two variables (`newFnEnv`) while a poller started by the same or an earlier
test read them, so `go test -race` failed every function test (finding 3 of the review of #518). Per-handler fields
were not taken: the poller would still read them, and two tests change them in the middle
(`TestFunctionPollerAndBackstop`, `TestFunctionScaleRolloutTime`).

**Diagrams updated:** none. [c3-components.md](c3-components.md) names `watchDeployment` without its parameters.

## 2026-11-30: PR #510, the sandbox chart carries the function objects (off: `functions.enabled` is false and nothing pins 0.2.0)

**What changed**

- Chart `proxcloud-sandbox` (`deploy/charts/proxcloud-sandbox`, 0.2.0 in the source): behind the value
  `functions.enabled`, default false. Off, the render is 0.1.0's but for the proxy image (the build of `main`
  `fd0afa97`, which holds the function mode of #494).
- Trust boundary, the portal's sandbox identity on the sandbox cluster: a second namespaced role,
  `proxcloud-function-namespace` (Deployments, their scale, Secrets write-only, pod lists, logs, the quota; no exec, no
  Sandbox kind). Mode shared: bound per `fn-*` namespace, and the RoleBinding policy holds each of the two roles to
  its prefix. Mode separate: cluster-wide rules, held by the new policy `proxcloud-function-objects` (both modes) to
  `fn-*` tenant namespaces and to Secrets of type `Opaque` or `kubernetes.io/dockerconfigjson`.
- The pod policy gains two rules that hold in `fn-*` alone: no mounted service account token, no volume.
- New policy `function-tenant-egress-internet`: internet egress for pods of a namespace labelled as a tenant and as a
  function tenant, under the guardrail's denies.
- Component `Sandbox proxy` in the chart: `FUNCTION_DOMAIN`, `PROXCLOUD_FUNCTION_WAKE_URL`, a cluster-wide list of
  Deployments, the portal's CA through `SSL_CERT_FILE`, and the wake token's version as a pod template annotation.
- No container, route, collection or job is added, and the platform BOM is not touched.

**Why**

- Serverless functions (v0.13.0) run as Deployments the portal's identity writes, so that identity needs rights on
  Deployments and Secrets it never had. A second role bound only in `fn-*` keeps a stolen token from gaining Secret
  writes in sandbox namespaces or exec in function namespaces. In mode separate no RoleBinding narrows the identity,
  and a Deployment in the release namespace would be a pod outside gVisor that could mount the proxy's key: an
  admission policy is the only place to refuse it.
- A function pod has no reason for a token or a volume, and a volume is how a Secret or a host path would reach it.
- The proxy reads its token once at start and the token is written outside the chart: without the version on the
  pod template a rotated token would leave every wake answered 401.

**Diagrams updated:** c2-containers.md (the chart's node; trust boundaries: the row of the portal's identity in a
function namespace, Planned); c3-components.md (the status of the row "Functions, cluster side": the role it binds is
in the chart's source).

## 2026-11-30: no function service for a sandbox provider with no placement (#553, functions, no new element)

**What changed:** no component, container, route or relation.

- `internal/platform/project/cloud_function.go`: `functionSvc` returns `errNoPlacement` (an `ErrDisabled`) with the
  provider, and builds no service, when `SandboxOffSince` reports no placement. `functionOf` takes that as a function
  read from its records (`c.fs` nil); `functionLive`, `functionDelete` and `functionLogs` ask no cluster then.
- `internal/platform/project/cloud_function_scale.go`: `DeleteProjectFunctions` skips the namespace delete for such a
  provider and drops the records and rows as before; the reaper logs nothing for it; a wake of one of its functions
  is `403`, as where functions are off.
- `internal/platform/project/cloud_function_deploy.go`: the deploy sync's pass over stuck rollouts logs nothing for
  such a provider and leaves the rollout to a run with a placement.
- `internal/platform/project/cloud_function_integration_test.go`: `TestFunctionNoPlacement`.

**Why:** the off of sandboxes takes the provider's identity away, and the function side still built a service from
it for every call. Each tenant call of a function route logged an ERROR (drills of v0.12.0-rc.3 and v0.12.0), and a
project with a function on that provider could not be deleted. The sandbox side already treats such a provider as
holding nothing on a cluster (2026-11-28, #524); the function side now does the same, at the one function every
caller goes through.

**Diagrams updated:** `c3-components.md` (C3e: the row "Functions, portal side", one sentence).

## 2026-11-30: a provider keeps at most 64 records of sandbox-proxy replicas (finding 6 of the review of #518)

**What changed:** no component, container, route, job or relation. In C3e **Functions, portal side**,
`internal/platform/project/cloud_function_proxies.go` gets `fnProxyMax` (64) beside `FunctionProxyWindow`, and
`recordProxy`, through which the activity route now writes a replica's report: after the write it deletes the
provider's `function_proxies` records past its 64 newest by report time. The collection of the entry below is
therefore "the last complete report of each proxy replica per provider, kept 90 seconds, at most 64 per provider".

**Why:** a record's id carries the replica name the report gives, and nothing bounded the names, so a holder of the
provider's function wake token could add a record with every report for the 90-second window. A real proxy runs a
few replicas and keeps reporting, so its records are the newest and never the ones dropped.

**Diagrams updated:** none; no element or relation changes.

## 2026-11-29: functions scale to zero and wake, and two jobs keep record and cluster equal (#518, v0.13.0, cannot be switched on)

**What changed**

- Component C3e **Functions, portal side** grows the half that acts by itself, in
  `internal/platform/project/cloud_function_scale.go` (the wake and activity routes, scaling on load, the reaper),
  `cloud_function_deploy.go` (the deploy sync) and the new `cloud_function_proxies.go` (what the portal knows of
  the proxy's replicas, and the token lookup). One function, `scale`, stays the only writer of a function's
  instance count; the reaper, the wake, the load and the sync all go through it.
- **A new relation: `sandbox-proxy` calls the portal** on `POST /api/v1/internal/functions/{id}/wake` and
  `POST /api/v1/internal/functions/activity`, in the main router beside the sandbox wake route and public in
  `pkg/auth` (no user credential). The trust boundary row "sandbox-proxy to the function routes" moves from
  Planned to Implemented on the portal's side: the bearer is the provider's `secret.functionWakeToken`
  (`sandbox.Config.FunctionWakeToken`, now read by `ExternalService.SandboxConfig`), compared in constant time
  against every provider before any lookup, and never `proxyWakeToken`. Nothing mints that token yet.
- **Two scheduler jobs**: `functionReaper` (every 15 s, lock held 10 s at least) and `functionDeploySync` (every
  minute at second 20, between the sandbox read at 10 and the charge at 30), with the debug triggers
  `run-function-reaper` and `run-function-deploy-sync`.
- **New data**: collection `function_proxies` (the last complete report of each proxy replica per provider, kept
  90 seconds, and the reaper's own last run); on a function record `readyAt` and `unreadyAt` per running interval
  and the four marks of scaling on load; `readyAt` on the `FUNCTION` cloud row. The deploy sync stamps the
  provider's `meterState.lastOkAt` after each good list of its Deployments.
- **The gate replaces the outright refusal** in `internal/platform/admin/sandboxprovider.go`
  (`checkFunctionsEnabled`, `functionGates`): the functions block is accepted while the job scheduler is on, a
  sealing key is configured, a proxy of the provider reported within 90 seconds (asked at the switch) and billing
  is not external. The release check lists the rows where the function side exists.
- `function.Service.Namespaces` lists a provider's function namespaces, for the sweep of the ones nothing on
  record needs.
- The MCP tenant toolset gains nine function tools (`internal/platform/mcp/tools_client.go`); a tool parameter
  can now send a body field as null (`param.nulls`), which is how stored registry credentials are removed.
- No new container, no new external system, no new network path from the portal: the proxy's calls come in on
  the portal's existing listener.

**Why**

- Without a reaper a function never stops and without a wake a stopped one never starts: this is what makes a
  function a function. It is also where the money is decided, since a function is billed for the time it is
  recorded as running. Hence the rules that have no counterpart for a VM: a start that never had a ready instance
  is no running interval at all; a stop is recorded even when the cluster does not take it; a reaper that was
  away ends an interval when its idle time ran out, not when it came back; after "off" nothing runs within one
  period.
- The proxy holds the request and the portal decides, so the billing check, suspension and the row that is
  billed have one writer. That needs a path from the proxy to the portal, which no platform had: the gate asks
  for a report that arrived over that path, with the provider's token, before functions may be offered. It is
  evidence that the wake works at this site, not an assumption about its routes.
- A token of its own because the sandbox wake token being empty is one of the two refusals of autoResume, a
  feature that stays held: filling it for functions would open that route to the function bearer.
- The sync applies a missing Deployment again from the record because a sandbox cluster of its own is rebuilt on
  a Kubernetes or image move: the functions come back from the portal's records, and nothing else would notice
  they are gone (the proxy only knows a function by its Deployment).

**Diagrams updated:** `c2-containers.md` (the trust boundary row), `c3-components.md` (C3e: the row "Functions,
portal side"). The relation sandbox-proxy to portal exists in the diagrams since the sandbox wake route; no
element moves.

## 2026-11-29: the billing engine can charge a resource by its running intervals (#495)

**What changed:** no component, container, route, job or relation. Three optional fields on the wire contract of a
billing resource and the engine's use of them; no provider sets them.

- `pkg/billingapi/resource.go`, `internal/platform/pricing/resource.go`, `apiadapter.go`: `chargeFrom`,
  `variableRate`, `earlierInterval`, all omitted when unset, so the charge request of every existing resource is
  byte for byte what it was (`internal/platform/billingclient/testdata/charge_request.golden.json` is untouched).
- `internal/platform/pricing/bill_build.go`: `getTimeUnitsDiff` counts from the later of the watermark and
  `ChargeFrom` cut to the unit; `updateBillItems` lifts the money cap for a `VariableRate` resource on minute and
  hour passes, never on a month pass; `SaveChargingToBill` rates an `EarlierInterval` on minute passes only and only
  when it is closed; `ProjectedAccrual` takes the resource's `VariableRate`. `advanceWatermark`, the first watermark,
  the cap and the two rounding functions are unchanged.
- `internal/platform/billing/forecast.go`: `ForecastResource` carries `ChargeFrom` and `VariableRate`; `unitsLeft`
  counts from the start of the running interval when that is after the watermark.
- `internal/platform/billingjob/remote.go`: `ResolveByProfileID` does not post a resource that sets any of the
  three fields to an external billing service.
- Tests: `test/integration/billing_equality_test.go` with `testdata/billing_equality.golden.txt` (the bills of
  every billable type after each of 23 passes, recorded before the engine changed),
  `test/integration/billing_intervals_test.go`, `internal/platform/pricing/bill_legacy_test.go` (the accrual as it
  was, compared over random pass sequences), `bill_interval_test.go`, `internal/platform/billing/forecast_interval_test.go`.

**Why:** a resource that scales to zero and wakes again (the functions of v0.13.0) must be billed for the minutes
it ran, on one bill item for its life. This engine's watermark moves only on a pass that charges or skips, never
with the clock, so without the start of the interval every wake would be billed back to the end of the interval
before it. One row per running interval (what a sandbox does) needs no engine change but charges a shared minute
twice at every scale change and puts one item per interval on the invoice. The engine of the product these
functions come from could not be carried: it counts whole units down and keeps a minute watermark that follows
the clock, where this one counts started units up and keeps `SkipInterval`. The change stands alone, before any
provider uses it, because it is on the path that bills every resource: the recorded bills and the old-against-new
test show that no existing item moves.

**Diagrams updated:** none (no element of C1 to C4 moves). `c4-code.md`: the two rows that name
`getTimeUnitsDiff` say what it counts from, and their line hints are refreshed.

## 2026-11-29: a first charge that closes a month ends no job dead (#530, billing, no new element)

**What changed:** no component, container, route or relation.

- `pricing.ChargeBillingResources` (`internal/platform/pricing/charge.go`): a pass at the end of a cycle that finds
  no `OPEN` bill and billable resources asks `Repo.cycleCharged` before it fails. With no receipt of a pass inside
  the cycle, the cycle never had a bill: the pass logs it and succeeds without a bill. With one, it returns
  `ErrChargeReconciliation` as before. The closing pass still never opens a bill. The function now calls
  `PrepareCharges` (bills and receipts tables) instead of `ensureBills`, so the receipt read inside its transaction
  never meets a missing table.
- `Repo.cycleCharged` (`internal/platform/pricing/receipt.go`, new): reads `billingChargeReceipt` for the profile, a
  month pass in `[cycleStart, cycleEnd)` or a minute or hour pass in `(cycleStart, cycleEnd)`: the passes that open
  the cycle's bill. The bounds are those of `durablejobs.BillingBacklogTx` without the closing passes.
- `test/integration/billing_month_boundary_test.go` (new): cron ticks through `chargefanout.Publish`, the durable
  queue, `billingjob` and the bill send with its backlog check, for a first start around a month's end, a bill
  deleted before the closing passes, and restarts across midnight.
- `docs/billing.md` (the month's last interval), `docs/durable-jobs.md`, [c4-code.md](c4-code.md) (two rows).

**Why:** a scheduler whose first pass is the one closing a month (started between about 23:59:30 and 00:00:30 UTC
on the last day) met a month without a bill, and the guard written for a bill that is gone made both closing jobs of
every profile with resources fail 8 times and end dead, with nothing to reconcile: no bill was ever there, and a
replay died again. Opening a bill there instead was rejected: the hour and minute closing passes are separate jobs,
so a start between them would get a bill with only one kind of rule, and a fresh bill re-bills a month whose bill
was deleted. So the month is not billed, the same as a start after 00:00:30.

**Diagrams updated:** none (no element of C1 to C3 moves). [c4-code.md](c4-code.md): the `ChargeBillingResources`
rows.

## 2026-11-29: the installer's sandbox cluster always has its system group (#533, installer only)

**What changed:** no new component, container, route or relation. Three placements move on the installer's sandbox
cluster; the managed platform's sandbox cluster and every chart are unchanged.

- `installer/playbooks/templates/sandbox-cluster.yml.j2`: the node group `sandbox-system`, Cilium's operator's
  selector (`ciliumOperatorNodeSelector`) and MetalLB's controller's values (`controllerNodeSelector`,
  `controllerTolerations`) no longer depend on a sandbox domain (`pc_sandbox_edge_on` is gone from the template). A
  domain site renders the values it rendered before; a site without one renders the same values.
- `installer/playbooks/55-sandbox-cluster.yml`: after the vendored agent-sandbox apply, a merge patch gives the
  controller's Deployment the system group's label as `nodeSelector` and that group's taint alone as toleration, the
  placement the sandbox chart gives it on the platform's cluster. The stage checks that `sandbox.network.nodes` holds
  `sandbox.nodes.count` plus `sandbox.system_nodes.count` addresses (`pc_sandbox_net_problem`'s new `machines`
  argument) and waits for both groups' Nodes to be Ready.
- Tests: `installer/tests/test_sandbox_cluster.py` (rendered both ways, the agent-sandbox patch read from the stage),
  `installer/tests/test_filters.py` (the range check), `internal/platformlife/sandbox_test.go` (the template no
  longer names the domain).

**Why:** the design keeps every holder of Secrets, or of rights that reach them, off the nodes where tenant code
runs (docs/managed-sandbox.md §4.5). Without a domain the installer's cluster had only sandbox workers, so Cilium's
operator and MetalLB's controller ran there, and the agent-sandbox controller, which may create pods in every
namespace, ran there on every installer site. The control plane is hosted on the services cluster, so the system
group is the only place for them; the owner left the choice to the team on 2026-11-29.

**Diagrams updated:** `c2-containers.md` (the sandbox cluster's row: the system group is always built and what runs
there).

## 2026-11-28: the default price of a sandbox minute (#527, seed values and a test, no code)

**What changed:** no component, container, route or relation, and no code of the product.

- `deploy/seed/price-plan-seed.json`: the two values of the rule `PLACEHOLDER sandbox: CPU + RAM per minute` are
  `0.00142` (`vcpus`) and `0.00018` (`ram_gb`), before `0.000134` and `0.000067`. Name, time unit, resource type and
  apply method are as they were; the GPU rule and the snapshot rule are not touched. The `_readme` gives the
  derivation.
- `internal/platform/pricing/seed_sandbox_test.go` (new, package `pricing_test`): reads the embedded seed, holds the
  rule to the two decimal strings, its name and its shape, and rates one minute of a sandbox as
  `billingresource.SandboxProvider` hands it over with `pricing.Engine` and every rule of the seed: `0.00160` for
  1 vCPU with 1 GiB. It is an external test package, as billing's cloud-type parity test: the pricing package itself
  still imports nothing of `internal/cloud`.
- `docs/pricing-rate-card.md`, `docs/managed-sandbox.md`, the comment in `deploy/seed/seed-operator.py`: the CPU + RAM
  rule is no placeholder any more; the rate card says what the price is modelled on and what it is not.

**Why:** the owner decided on 2026-11-28 that sandboxes are priced like AWS Lambda and its peers; the seed held
placeholders (the server rates divided by 60) until then. The rule's name keeps the word PLACEHOLDER because
`seed-operator.py` matches rules by name: a renamed rule would be added beside the old one on a seeded site, and
every matching rule adds up in the charge. The test is there because nothing held the numbers before, and a seed
value that drifts is a price that changes without a decision.

**Diagrams updated:** none (no element or relation of the model changed).

## 2026-11-28: the separate sandbox cluster comes up on its tainted nodes (#525, drill of v0.12.0-rc.2: E4-A)

**What changed:** no new component, container, route or relation. Four new values of the cluster chart, and the two
writers of a sandbox cluster set them. One placement moves: MetalLB's controller of a sandbox cluster with a system
group runs on that group, no longer on a sandbox machine.

- `deploy/charts/proxmox-kamaji-cluster` 0.1.20: `ciliumOperatorTolerations` (`templates/addons.yaml`). When set,
  Cilium's operator gets its own list of tolerations (repeated from Cilium 1.18's values, which the value would
  otherwise replace) and the taints named. Empty, the operator's values are what they were.
  `ciliumOperatorNodeSelector`, same file: node labels the operator's node must carry, with Cilium's own
  `kubernetes.io/os: linux`. Empty, no selector is rendered.
  `proxmox.metallb.controllerNodeSelector` and `proxmox.metallb.controllerTolerations`, same file: they become
  `controller.nodeSelector` and `controller.tolerations` of MetalLB's values. Both empty, MetalLB's values have no
  `controller` key and are what they were.
- `internal/platformlife/sandbox.go`: `SandboxClusterValues` sets it to the two taints a machine of `pc-sandbox`
  joins with (`sandboxJoinTolerations`) and the selector to the system group's label (`sandboxSystemLabel`), holds
  MetalLB's controller to the same label with the system group's taint alone to tolerate, and
  refuses a cluster chart before 0.1.20, the one a cluster keeps from the run that began it included. `SandboxProblems` refuses `placement: separate` at the save and in the Check's `spec` row on a BOM
  whose tenant cluster chart is older, and names the order that works (off, the upgrade, then separate). `internal/cloud/kamaji/config.go`: `OperatorTolerationsChartVersion`.
- `installer/playbooks/templates/sandbox-cluster.yml.j2`: the same tolerations for the installer's sandbox cluster,
  and the operator's selector and MetalLB's controller values when it renders the system group
  (`pc_sandbox_edge_on`).
- `internal/platformlife/sandbox_run.go`: `sandboxCluster` gives the machines of the cluster 60 minutes of stage
  `workload-platform`, from its first look that finds one missing (`sandboxMachinesStall`, noted in the stage's
  receipt as `sandboxMachinesAt`), and starts the stage's 20 minutes again, once, when every machine is Running.

**Why:** the drill of v0.12.0-rc.2 could not build `separate`. The cluster's control plane is hosted, both node
groups join tainted, and Cilium's operator tolerates neither taint, so it was never scheduled. It registers Cilium's
CRDs: without them no agent starts, no node becomes Ready, and the sandbox chart is refused. The run waited for that
chart's identities, and the provider sync that takes the taint off needs the kubeconfig the run stores only after
that wait. Only the operator gets the toleration: it is the one thing a node needs before it can be Ready, and
nothing that serves tenants moves onto a machine without a VM firewall. The selector is there because the operator's
ClusterRole reads the Secrets of every namespace: a sandbox machine carries no taint but `unsecured`, so the
toleration alone would let the operator share a node with tenants' code, whose kubelet can ask for its token.
MetalLB's controller is moved for the same threat: its ClusterRole may rewrite its own ValidatingWebhookConfiguration,
whose Service points at the controller's pod, so a holder of its token on a sandbox machine could have the API server
send it every Secret that is written. It gets the system group's taint alone to tolerate, so it starts once that
group is fenced, and no run waits for it. The stage has two clocks because the
machines were cloned on the stage's time (8.5 of 20 minutes on the lab; a slower store would have ended the stage
before a machine ran) and the chart's next try comes minutes after Cilium is up. The refusal at the save is there because a BOM that names an older chart builds two machines and then
waits in vain. The BOM is not moved here: chart 0.1.20 has to be published by its tag first.

**Diagrams:** none changed. `c2-containers.md` names chart 0.1.20 in the row of the cluster chart.

## 2026-11-28: a sandbox provider with no placement (#524, drill of v0.12.0-rc.2: E5-A, E3-B)

**What changed:** no new component, container or route. One new relation inside the API: the platform run tells the
admin handler when the sandbox provider's placement ends, and the API makes one pass over the sandbox providers when
it starts.

- `internal/platform/externalservice/sandbox.go`: `SandboxOffSince` (new) reads a sandbox provider with no placement:
  `config.sandbox.offSince` and no `secret.kubeconfig`, both.
- `internal/platformlife`: `SandboxProviderOff` (new, `sandbox_off.go`) takes the identities off a sandbox provider
  row and writes the mark; `Runner.SandboxOff` (new hook) is called by `removeSandboxAccess` when the sandbox pool is
  empty (an off, a Remove, the off after a failed build); `AdoptProvider` takes the mark off at the next build.
  `sandboxProjectNamespacesGone` (new) deletes the provider's `sb-<project>` namespaces on the platform cluster at the
  start of an off of `shared`, before the sandbox chart's Application.
- `internal/platform/admin/platform_sandbox.go`: `PlatformSandboxOff` (new) is the hook's write, under the
  installation's run lock; `PlatformSandboxOffRepair` (new) runs once from `cmd/api` at the start and gives the same
  write to a DISABLED sandbox provider without the mark, of an installation that records no built sandboxes.
- `internal/cloud/sandbox`: `EndRowsOff` (new, `syncprovider.go`) ends and archives SANDBOX rows without a cluster;
  `Service.live` reads a 403 in a project namespace that a read of the namespace says is absent as no sandboxes.
- `internal/platform/project/cloud_sandbox.go` (`teardownSandboxes`, `DeleteProjectSandboxes`),
  `internal/cloud/syncjob/sandboxgate.go` (`syncSandboxService`) and `e2b_registry.go` (the prune) ask no cluster for
  a provider with no placement. `admin/sandboxprovider.go`: the release check names the reason.

**Why:** the off took the cluster's identity away and left the provider row its kubeconfig, so the teardown of
every attached project answered 401 for good and no such project could be deleted; with `shared` the projects'
namespaces stayed on the platform cluster. The state is written by the one actor that knows it (the run, when the
pool is empty) and read by the three callers that would otherwise ask a cluster that is gone. It is not inferred
from an error: a provider with a kubeconfig whose cluster refuses or does not answer keeps failing, since its
namespace may still run a tenant's code. The pass at the start exists because v0.12.0-rc.2 left rows that no run
will visit again. No route detaches a project from a provider; that stays out of this release.

**Diagrams updated:** none.

## 2026-11-28: the sandbox read no longer rests on a build namespace (#524, drill of v0.12.0-rc.2: E2-B, E3-e)

**What changed:** no new component, container, route or relation. Two functions of the sandbox service and the
minutely read of the sync job.

- `internal/cloud/sandbox/build.go`: `buildPods` (new) is the one list of pods in `sbx-build`; `ListBuilds`,
  `ActiveBuildWorkers`, `RegistryRefsInUse` (`service.go`), `ListMirrorPods` and `ListAllMirrorPods` (`mirror.go`) go
  through it. It reads a 404, and a 403 while `GetNamespace` says the namespace does not exist, as no pods; every
  other error stands. `ListBuilds` returns nothing without asking when the provider has no `templateRegistry`.
- `internal/cloud/syncjob/sandboxgate.go`: `syncSandboxService` returns its error and skips a project with no SANDBOX
  row on a DISABLED provider; `RunSandboxState` logs a failing read once per provider and run (ERROR live, WARN
  disabled). `job.go`: the 15-minute sync leaves the report of a DISABLED provider's failing read to that line.

**Why:** a managed platform's sandbox provider has no registry and its chart makes no `sbx-build`; on a shared
cluster the portal's identity holds no right there, so the list of builds answered 403 and `SyncProvider.List`
failed the whole read of every project, every minute. No ended sandbox was archived and a lost one would have been
charged until its timeout. A refusal is read as "nothing" only where the namespace is proved absent, because three of
the callers delete or end things on the word of that list. The read of a DISABLED provider goes on because its
sandboxes run until they end; it stops per project when no row is left, since after an "off" the cluster is gone.

**Diagrams updated:** none.

## 2026-11-28: the run's certificate for sandbox-proxy is a server certificate, and a run replaces one that is not (#523, drill of v0.12.0-rc.2: E2-A)

**What changed:** no new component, container, route or relation. What a client of a managed platform's sandboxes
trusts changes shape, not place: it is still the one PEM in `status.sandbox.certificate`.

- `internal/platformlife/sandbox_run.go`: `selfSignedWildcard` makes one self-signed server certificate (CA false,
  key usage digitalSignature, serverAuth, `*.<domain>` and `<domain>`, five years) instead of one marked as a
  certificate authority. `certificateProblem` (it replaces `certificateFor`) says why a run does not keep a stored
  certificate: marked as an authority, another domain, or within 30 days of its end. `applySandboxTLS` makes a new
  one then, for both placements, and logs that it did.
- `internal/platformlife/sandbox.go`: `sandboxCertificateChange`, the plan row `sandbox-certificate` (stage
  `workload-platform`, no class), from the same reading.
- `web/admin/src/pages/platform/PlatformPage.tsx`: the download is named `<installation>-sandbox.crt`.

**Why:** the drill of v0.12.0-rc.2 ran the E2B Python SDK at the version the repository pins (2.63.0) against a
managed platform, and every command and file call failed: sandbox-proxy served a certificate marked as a certificate
authority, and the SDK's transport since 2.36.0 (rustls) refuses that from a server. One certificate was kept, rather
than an authority and a certificate signed by it, because the certificate is handed over as one file that tenants add
to their trust store, and nothing renews a certificate between applies. What the key of that file can sign depends on
the client's library: OpenSSL, Go and Node accept nothing else signed with it, and rustls accepts whatever it signs (it
does not read the authority mark of a certificate it is told to trust), as every client did with the certificate of
rc.2. The key is in the proxy's Secret. An authority whose key stays sealed in the record would close that for rustls
too; this change does not make one. The detection exists because platforms built by the two release candidates hold
the refused shape, and the row because a new certificate is a new file for every client.

**Diagrams:** none changed. `c3-components.md` names `sandbox_run.go` under Platform runs already; the trust
relation (client trusts the published certificate of sandbox-proxy) is the same.

## 2026-11-28: small findings of the drill of v0.12.0-rc.2 (#522, E2-c price rule, E2-d sync log, E3-d phase, E1-a wording)

**What changed and why**, one finding of the lab drill each. No new component, container or route.

- **E2-c, a sandbox price rule before "live".** `internal/platform/admin/platform_sandbox.go`, `sandboxprovider.go`:
  `sandboxUnpriced` refuses a platform's sandbox provider "live" (`409`, in the answer of `checkSandboxGoLive`, beside
  the scheduler and the release gates) while no enabled public price plan that bills the provider has a rule of
  resource type `sandbox`. It reads the plans as the unpriced flavors guard does
  (`pricing.SelectPricePlansForService`, `ApplicableRules`). The texts that promised a placeholder rule
  (`sandboxNeedsScheduler`, `platformlife.SchedulerOffSandboxNote`, the install form, the docs) say that the Platform
  setup defaults add none. *Why:* a site set up with those defaults has no sandbox rule, the charge rates an unmatched
  resource as nothing without a word, and three texts said a placeholder rule existed. Saying the truth and refusing
  "live" is the smallest change that leaves no managed site charging nothing unknowingly: the defaults run once, so a
  rule added there reaches no existing site, and a rule added at an upgrade would charge a rate its operator
  never chose.
- **E2-d, the sync during a sandbox build.** `internal/cloud/syncjob/sandboxfw.go`, `job.go`, `cmd/api/main.go`:
  `logSandboxWorkers` logs the sandbox pass's missing kubeconfig (`errSandboxKubeconfigMissing`) as INFO while a run of
  the owning installation is not finished, and as the ERROR it was otherwise. One new relation inside the API process:
  the provider sync asks the platform runs (`Job.WithPlatformRunActive`, wired to `platformlife.Store.ActiveRun`).
  *Why:* a run writes the sandbox pool at stage `cluster` and the kubeconfig at stage `register`, so every build passes
  through that state, and a timed sync logged an ERROR for it.
- **E3-d, the phase after a refused run.** `internal/platformlife/sandbox_run.go`, `stages.go`, `runner.go`, `run.go`,
  `job.go`: `sandboxRefusal` holds the three refusals of the sandbox settings; stage `validate` asks it before the
  preflight and stage `cluster` asks it again (`sandboxAccess`). `Run.FromPhase` records the installation's phase at
  `StartRun`; `finish` puts it back for a run that `validate` refused this way and that is not an upgrade's. *Why:* a
  refused run that changed nothing left a ready platform's record in phase `failed`. Refusing at the first stage,
  which writes nothing, is what makes "nothing was changed" true for the whole run and not only for stage 7.
- **E1-a, wording.** The upgrade note's "a few seconds" without a database is replaced by the lab's figures
  (`CHANGELOG.md`, `deploy/compose/README.md`). No code.

**Diagrams updated:** none (no element or relation of the model's diagrams changed; the new call stays inside the API
container).

## 2026-11-27: an off of sandboxes leaves nothing behind (#514, drill of v0.12.0-rc.1: Z3-B, Z2-c, Z4-d, Z3-C, Z4-e, Z4-c, Z2-d, Z4-b)

**What changed:** no new component, container, route or relation. One new file in the platform runs, and existing
functions read before they write.

- `internal/platformlife/sandbox_off.go` (new): `sandboxCRDsGone` deletes the four agent-sandbox definitions
  (`sandboxCRDs`) from the platform cluster once the sandbox chart's Application is gone, each only when no object of
  its kind is left in any namespace, and waits for them. `sandboxGroupGone` deletes the shared group's machine and
  bootstrap templates and then its InClusterIPPool from the seed when no MachineDeployment, MachineSet or Machine of
  the group is left, and waits for the pool. `cluster.go` calls it at the end of stage `cluster`, before
  `sandboxSettled` takes the access on Proxmox away; `sandbox_run.go` calls the first from `sandboxAppsGone`.
- `internal/platformlife/sandbox_run.go`: `sandboxAccess` lists the pools and creates the sandbox pool only when it is
  missing. `sandboxAppsGone` sets `argocd.argoproj.io/refresh` on an Application that is in deletion.
- `internal/cloud/pve/access.go`: `SetSandboxPoolAccess` reads the ACL and writes the row only when it is not there;
  `RevokeStaleClusterTokens` (new, the sandbox mint's) lists the user's tokens before each delete (`revokeMinted`,
  the listing `RevokeClusterCSIToken` already did). `RevokeClusterTokens`, and with it what a tenant cluster's mint
  and release send, is unchanged.
- `internal/cloud/kamajik8s/client.go`: `DeleteClusterScoped`.
- `internal/platformlife/sandbox.go`: the plan row `sandbox` names the storage plugin's pods being replaced for the
  shared group (`sandboxCSIRoll`), and the row `sandbox-access` of an off has its own text.
- `internal/platformlife/preflight.go`: the Check's row `scheduler` is always there (`SchedulerOnNote` while it runs).
- `internal/platformlife/sandbox_provider.go`, `cmd/api/main.go`: `SandboxWithoutMirror`; the sandbox template update
  runner's look for mirror worker pods skips an installation's own sandbox provider without a mirror account.

**Why:** the drill of v0.12.0-rc.1 on the lab. After an off of `shared` the address pool, two templates and four
definitions stayed, and the Application `pc-platform` read OutOfSync from then on, because it never prunes. A run
created the pool at each of its 23 looks at stage `cluster` (22 answers of 500) and wrote the row 23 times; the first
mint deleted a token that did not exist. The API logged a WARN every ten minutes for a namespace the platform's
sandbox chart does not make. The off of `separate` kept its token 8.5 minutes after the last machine was gone.

The proxmox-csi node plugin's pods are still replaced when the shared group comes or goes: the node affinity that
keeps the plugin off the sandbox machines is rendered with the group alone, so that an installation without
sandboxes renders the storage component as before. It is now said in the plan and in the guide.

The access is not taken away earlier in the off of `separate`: CAPMOX needs the token until the ProxmoxCluster and
the ProxmoxMachines have lost their finalizers, and the record that drives the rest of the off is deleted last.

**Diagrams updated:** none (no element of C1 to C3 moves). [c3-components.md](c3-components.md): the file list of
the row Platform runs.
## 2026-11-27: a sandbox machine's own cluster passes the cluster firewall, and the run writes the isolation rules (#515, drill of v0.12.0-rc.1)

**What changed:** no new component, container, listener or route. One rule kind more in the managed rule set of the
cluster firewall, one key more in a provider's `config.sandbox`, one more reading in the `fence` gate, and one more
writer of the isolation set (the platform runner).

- `internal/cloud/pve/sandboxfw.go`: `clusterFlows` is the one list of what a sandbox worker opens toward its own
  cluster outside its range (a cluster of its own: TCP API and konnectivity to the control plane; a node group of a
  shared cluster: TCP API to the endpoint and the peers, and `sandboxNodeFlows`, UDP 8472, TCP 4240 and ICMP, with
  the peers). `SandboxFirewall.generation` renders the VM firewall from it; `SandboxClusterAllow` writes it as
  allow entries (`proto dest[,dest] [dport]`); `sandboxReach` and `forwardVerdict` read a cluster rule list top
  down and say whether a flow is dropped before an ACCEPT covers it. `CheckSandboxFence` reads the cluster rules
  and calls `sandboxReach`.
- `internal/cloud/pve/network.go`: `isolationRules` writes one `FORWARD ACCEPT` per cluster flow of its allow
  entries (`clusterAccepts`), below the endpoint ACCEPTs and above the sandbox DROPs. A flow into `cidrPool` is
  skipped.
- `internal/platform/externalservice/proxmox.go`: `PVESandbox.ControlPlane` (`config.sandbox.controlPlane`,
  `address:port`); `PVESandboxEndpoints` puts `pve.SandboxClusterAllow(controlPlane, peers)` before the endpoints,
  so every caller of the isolation reconcile and check gets it with no change of its own.
- `internal/platformlife/sandbox_provider.go`: `SandboxSiteConfig` writes `controlPlane` for `shared` (the address
  and port `WorkloadServer` gives the kubeconfigs).

- `internal/cloud/pve/sandboxfw.go`: the workers' rule for the internet is three ACCEPTs (TCP
  `sandboxInternetTCP` = every port but 25, UDP, ICMP) in place of one for every protocol and port (finding Z2-e:
  TCP 25 was open from the machine itself). A changed rule set is a new generation.
- `internal/platform/admin/sandboxprovider.go`: `Handler.checkSandboxGoLive` reads the release gates also when the
  scheduler is off, and its `409` names both (findings Z2-f, Z2-g; no route, status or field changes).
- `internal/cloud/pve/network.go`: `Service.WriteProviderIsolation` (the provider-wide set for a config, with no
  project and without the refusals of `ReconcileProviderIsolation`, read back; `ErrIsolationNotInPlace`) and
  `Service.IsolationDiffersOnlyIn` (the set in place differs from the config's only in what names given networks).
- `internal/platformlife/sandbox_provider.go`: `acq.sandboxIsolation` reads the provider again and calls
  `WriteProviderIsolation` under `Runner.SDNLock`; `sandbox_run.go` calls it after the write of the range in
  `sandboxAccess` (stage `cluster`) and after its removal in `removeSandboxAccess` (off, Remove). A new relation in
  words only: the platform runner now writes cluster firewall rules of the isolation set, which until now only the
  sync job and the project handlers did.
- `internal/platformlife/preflight.go`: `Preflight.isolationRow` (the row, taken out of `Run`) answers a warning
  when `Preflight.ownSandboxOnly` holds, so stage `validate` does not stop on the installation's own range.

**Why:** two findings of the drill of v0.12.0-rc.1 (2026-11-26). Z3-A and Z4-A: the run left the rules to the next
provider sync, and until then its own Check failed and every run stopped at stage `validate`, the off included.
Z2-A: the DROP of the sandbox range to the blocked networks
covers the platform's API address and node range, and on a node with `net.bridge.bridge-nf-call-iptables` at 1 the
forward chain also sees bridged frames, so a shared sandbox machine could not open a connection to its cluster while
the gates read ok. ACCEPTs above the DROP rather than holes in it: a destination list cannot leave out a port.

**Diagrams updated:** none (no element of C1 to C3 moves). [c4-code.md](c4-code.md): rule 6 of the managed rule
set, the sentence on what the forward rules see, the `Service.CheckSandboxFence` row, the rows
`Service.WriteProviderIsolation` and `acq.sandboxIsolation`.

## 2026-11-27: PR #513 functions API with deploy, roll back and secrets (v0.13.0, switched off)

**What changed**

- New component, C3e, **Functions, portal side** (`internal/platform/project/cloud_function*.go`): Implemented,
  switched off. The project routes `/api/v1/project/{id}/functions` (list, create, get, change, delete,
  deployments, rollback, suspend and resume, logs), the records `functions`, `function_deployments` and
  `function_hosts`, the deploy flow with its in-process poller, and the one writer of a function's instance count.
  No function can be created: the provider save refuses `config.sandbox.functions.enabled: true`
  (`refuseFunctionsEnabled`), and without that block on the routes answer `403` to all but a read and a delete.
- **Functions, cluster side** (`internal/cloud/function`): from "not wired" to used by those routes. Still no job
  and no chart object.
- New data: three collections, one `FUNCTION` cloud row per function (the row type exists since #496), and
  `functionQuota` on the project document, written only by the new operator route
  `PUT /api/v1/admin/project/{id}/function-quota`.
- `ExternalService.SandboxConfig` now reads the provider's `functions` block; `GET /project/{id}/service` carries
  a `functions` block only where functions are offered; `GET /project/{id}/quota-usage` carries `functions` on a
  sandbox service.
- `TeardownProject` gains a first leg, `DeleteProjectFunctions`: the project's `fn-<project>` namespace on every
  sandbox provider, then records and rows. A failure keeps the project in deletion.
- No new container, no new external system, no new credential and no new network path: the portal reaches the
  sandbox cluster with the identity and kubeconfig it already holds for sandboxes. The trust boundary row
  "sandbox-proxy to the function routes" stays Planned: those routes are not in this change.

**Why**

- v0.13.0 brings serverless functions from container images. This is the API half that has no timing of its own:
  what a function is in the portal's records, how a deployment is made and undone, how its secrets are kept. The
  half that acts by itself (scale to zero, wake, the jobs that repair, the gate that lets an operator switch
  functions on) follows, and until it does nothing may be enabled: without a reaper a function never stops, and
  without a meter it is never billed.
- Secrets are sealed with the key and the construction the load balancer certificates use, bound to their place:
  a database row copied or edited by hand cannot make one tenant's value run in another tenant's function.
- The function quota is a document of its own because the project's quota document is read as a Proxmox quota as
  soon as it holds a key that is not a sandbox key, and an absent key there is unlimited: a function limit in it
  would lift a project's server, vCPU, memory and disk limits.
- Record and cloud row are written in one transaction, and the count under the record's lock, because the row is
  what the meter will read: a boundary of a running interval that is in one and not in the other is a minute
  billed twice or never.

**Diagrams updated:** `c3-components.md` (C3e: the new row, the status of "Functions, cluster side"). No diagram
element moves: the relation portal to sandbox cluster exists.
## 2026-11-26: the load balancer gateway bounds a cluster's calls (#492, Known issues of v0.11.1)

**What changed:** no new component, container, listener, route or relation, and no new wire field. One existing
handler refuses one case more.

- `internal/cloud/lbgw/gateway.go`: `Handler.ServeHTTP` asks `Handler.overLimit` once the credential is accepted
  and before it writes the last call or reads the body. Each cluster id has 30 calls at once and one more every
  2 s (`rateBurst`, `rateEvery`), kept in the handler's memory beside `audited` and `denied`. Over it the answer is
  `429` with `Retry-After` and the reason `TooManyRequests` (`ReasonTooManyRequests`), with one log line and one
  audit event per cluster a minute (`rateSaidEvery`). A refused credential never reaches it.
- `internal/cloud/lbgw/gateway_test.go`: `TestClusterRateLimit`, on the tests' clock, with another cluster's call
  in the same instant as its control.
- `cmd/lb-controller/watch_test.go`: `TestStateRefusedAtTheGatewaysLimitStillLands`, the controller with its
  watch against `lbgw.Handler`: the state the gateway refused is at the portal with no further change in the
  cluster. No controller code changes.

**Why:** the gateway took every `PUT /lb/v1/state`, and since the controller watches (chart 0.1.19) a Service that
flaps makes about one a second, each one a credential lookup, a body of up to 64 KiB and a write of the state. One
tenant could keep the portal's database busy for as long as it liked. The controller is not changed: the one of
v0.11.1 reports any refusal as a Warning Event on each Service, takes no address from that turn and sends its
whole state again later. The count is per API process, so two replicas take twice as many; a count in the
database is the step after, if that shows.

**Diagrams updated:** none (no element of C1 to C3 moves). [c4-code.md](c4-code.md): the `lbgw.Handler` row.
## 2026-11-26: a balancer's row says when the platform tries a waiting change again (review of v0.11.1-rc.3, #490)

**What changed:** no component, container, relation or wire field. One sentence of `statusMessage` and one log line.

- `internal/platform/project/cloud_lb_pair_pve.go`, `lbRetrySays`: what a row with a waiting change says of the
  retries, built from `lbRetryEvery` and `lbRetryTries`, the values `Handler.lbRetry` runs on: "the platform tries
  again by itself every 20 s for 2 minutes, and after that at the next services sync or at the next change".
  `lbPairStatus` (a tenant's pair and a cluster's pair) and `Handler.lbApplyLocked` (a balancer on one VM) end
  their message with it.
- `Handler.lbRetry`: a loop that ends after its last pass with the change still waiting writes one WARN line with
  the balancer's key and the number of tries. A loop that a pass ended writes none.

**Why:** the row said "the platform tries again within half a minute, by itself", also after the sixth and last
retry, when nothing tried again before the next services sync or the next change; on a site without a scheduler
that is the next change. The log had no line for the end of the retries either (review of `v0.11.1-rc.3`, open
finding 4; a known issue in the release notes of v0.11.1). No state was added and nothing tries more often or
longer than before.

**Diagrams updated:** none (no element of C1 to C4 moves). The row of `Handler.lbApplyPair` in
[c4-code.md](c4-code.md) names the sentence and the line.

## 2026-11-26: a cluster is offered its update when only the controller image changed (lab drill of v0.11.1-rc.3, step F)

**What changed:** no component, container, route or relation. Two read fields, and what two existing actions go by.

- `internal/cloud/kamaji/values.go`: `Config.LBControllerBehind` (new) says whether the image in a cluster's
  `loadBalancer` block is another than the portal's (`Config.LBControllerImage`); `SetChartVersion` writes the
  image by the same condition.
- `internal/cloud/kamaji/service.go`: `ClusterPin.LBControllerBehind` (`lbControllerBehind` in
  `GET /admin/service/{id}/k8s-clusters`) and `ClusterPin.Behind`, which the operator's "Bump all"
  (`admin.kamajiClusterBumpAll`) now goes by where it compared chart versions.
- `internal/cloud/kamaji/syncprovider.go`: the tenant's cluster data carries `lb_controller_update: true` while it
  holds and the provider has a chart pin (without one the tenant's action refuses). The key is absent otherwise, so
  the row of a cluster that needs nothing does not change.
- `web/client/src/pages/platform/KubernetesPage.tsx`, `web/admin/src/pages/system/CloudProviderDetailPage.tsx`: the
  offer and what it says; the operator's row and count.

**Why:** the offer compared chart versions only, and the controller's image moves with the same action: a release
that changed only the controller reached a cluster on the provider's chart through the operator's per-cluster
action alone.

**Diagrams updated:** `c4-code.md`, the row of `LBController` / `SetChartVersion`. C1 to C3 are unchanged.

## 2026-11-26: a tenant balancer's floating address row is written with the allocation (lab drills of v0.11.1)

**What changed:** no component, container, route or row field. Who writes one existing row, and when.

- `internal/platform/project/cloud_lb_pve.go`: `lbOwnAddressRows` (new) writes the `FLOATING_IP` row of each public
  address a tenant's balancer holds that has none, through `lbAddressRows` of the cluster's pass. It is called by
  `lbPlugPublic` (a single VM's address, taken before the first boot), by `pveCreateLBPair`
  (`cloud_lb_pair_pve.go`, the pair's VIP) and by `lbApplyOnce` (every pass, for a balancer older than this).
  `lbGiveBack` (new) is the release of an owner's addresses with the archive of their rows: `lbDestroy` used the two
  calls for a pair, and a single VM's failed build now archives the row too.
- `internal/platform/project/cloud_lb_address_rows_integration_test.go`: `TestLBTenantAddressRows`.

**Why:** the provider sync alone wrote that row, so a tenant's list missed a live address for up to a sync interval
and a balancer made and deleted between two syncs was never listed or billed. The cluster's balancer has written
its rows with the allocation since #452.

**Diagrams updated:** `c4-code.md`, the rows of `pveCreateLoadBalancer` / `lbPlugPublic` and of `pveCreateLBPair`.
C1 to C3 are unchanged.

## 2026-11-26: the Compose install's PostgreSQL image is pinned by digest (the site's upgrades to v0.11.0 and v0.11.1)

**What changed:** no component, container or relation: the PostgreSQL container of the one-host install is the
same container, named by one build.

- `deploy/compose/compose.yaml`: `postgres:17.12-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73`
  where the version alone stood.
- `deploy/tests/test_compose_production.py`: `test_the_database_image_is_pinned_by_digest`.
- `deploy/compose/README.md`, `.github/dependabot.yml`: the line, and what a change of it does at an upgrade.

**Why:** the publisher rebuilt the tag, and a site's running container was a build the tag no longer named: the
next recreate would have started another build unasked.

**Diagrams updated:** none (no element of C1 to C4 moves).

## 2026-11-26: a project's scheduled delete is refused when no job will carry it out (lab drill of v0.11.1, R4-o2)

**What changed:** no component, container, route or relation. One refusal more inside one code element.

- `internal/platform/project/service.go`: `Service.ScheduleDeletion` refuses with `errNoDeletionJob`, the `409` of
  `Service.DeleteNow`, when nothing in the installation runs the deletion job (`SetNoDeletionJob`: the job scheduler
  and the debug triggers are off). `Service.CanScheduleDeletion` is the same check plus "the project resolves", and
  `cmd/api` wires it as the operator API's pre-check (`admin.ProjectCloudOps.CanDelete`), where a closure that only
  resolved the project stood.

**Why:** with the scheduler off, `DELETE /project/{id}` answered `200 SCHEDULED_FOR_DELETION` for a delete that no
job would ever carry out, while the delete-now route answered `409` and said why.

**Diagrams updated:** none (no element of C1 to C4 moves).
## 2026-11-26: an appliance that joins waits for a first appliance that refused to be told of it (review of #446)

**What changed:** no component, container, wire field, file on an appliance or relation. One condition of one pass.

- `Handler.lbApplyPair` (`internal/platform/project/cloud_lb_pair_pve.go`): an appliance keepalived never ran on
  gets no keepalived push in a pass in which an appliance keepalived runs on refused its own keepalived push (any
  error that is not `pve.ErrLBNotReady`). It reads `building`, "it waits for appliance N, which did not take the
  change that tells it of this one", and the next pass tries both, in `lbPushOrder`'s order. Not for a push that is
  held (the hold window is as it was, `HeldSince` untouched), not beside an appliance whose keepalived is stopped,
  and not in a pair on which keepalived never ran at all.

**Why:** `lbPushOrder` tells the appliance that served alone of its peer first, so that the peer's keepalived starts
as a standby that hears a master. A refused push did not stop the pass from going on to the new appliance, which
then heard nothing, became a second master and held the addresses beside the first until the next pass (known issue
of v0.11.1). The guard is for a refusal only, which comes from an appliance that answers: one that hangs is held,
and the new appliance goes ahead after the window, so it can still take over from it.

**Diagrams updated:** none (no element of C1 to C4 moves). `c4-code.md`: the row of `Handler.lbApplyPair`.

## 2026-11-26: PR #494, sandbox-proxy gains a function mode (off: nothing sets `FUNCTION_DOMAIN`)

**What changed**

- Component `Sandbox proxy` (`cmd/sandbox-proxy`, `internal/sandboxproxy/fn.go`, new): behaviour added behind an
  environment variable. With `FUNCTION_DOMAIN` the same process also routes `<name>-<6 hex>.<domain>` to a ready pod
  of a function's Deployment (`WithFunctions` in `handler.go` in front of the unchanged sandbox handler,
  `functionHost` in `target.go` as the only rule that sends a request there). It reads the cluster only: one list of
  `apps/v1` Deployments carrying `proxcloud.io/function-host`, kept 2 s (`K8sFnLookup`), and the pods of one
  function in its `fn-*` namespace (`K8sFnPods`).
- New relation, proxy side only: `sandbox-proxy` to the portal's function routes, `POST .../internal/functions/{id}/wake`
  and `POST .../internal/functions/activity`, with `PROXCLOUD_FUNCTION_WAKE_TOKEN`. The routes do not exist in the
  portal yet: Planned in the trust table.
- No container, chart object, route, collection or job is added, and the sandbox chart renders as before.

**Why**

- Serverless functions (v0.13.0) are served on the sandbox proxy's address under the sandbox domain, one proxy and
  one certificate, and scale to zero: the proxy is where a request for a sleeping function is held and where
  traffic is seen. The proxy ends TLS and is reachable by whoever reaches its address, so the mode is built for an
  edge: no lookup per made-up name, a bound on held requests, a wake token apart from the sandbox one (filling the
  sandbox token would lift a guard of sandbox auto-resume), and no client header taken for the client's address.

**Diagrams updated:** c3-components.md (C3e: the `sandbox-proxy` node and the `Sandbox proxy` row), c2-containers.md
(trust boundaries: the row for the function routes, Planned).

## 2026-11-26: the load balancer controller steps down on `413` as on `400`, and sends a short keep-address value of a Service being deleted (#487)

**What changed:** no component, container, listener, route or wire field. Two behaviours of `cmd/lb-controller`,
and the row of `controller.turn` and `gateway.put` in [c4-code.md](c4-code.md) says them.

- `gateway.put` (`cmd/lb-controller/main.go`): the two step-downs of a request, without the Services being deleted
  (`gone`) and to the request of protocol 1, follow a `413` as they follow a `400`. A `413` to a request that had
  neither is one request and is reported as it is.
- `lbgw.GoneAnnotations` (`internal/cloud/lbgw/annotations.go`): the keep-address value of a Service that is being
  deleted goes without the spaces around it and with 8 characters at most; a longer one ends in `~`, so that the
  cut never reads as a boolean.

**Why:** a portal of before v0.11.1-rc.3 (and v0.11.0) measures the whole body against the state's 64 KiB before
it reads a field, so with a state near that limit the request that names a Service being deleted was answered
`413`, no shorter request followed, every Service was told `TooLarge` and the Service stayed Terminating while the
portal was rolled back. And 50 Services being deleted with keep-address values of 256 characters were over the
gateway's 16 KiB for them: it answered `400`, and the request without `gone` dropped the wish of every one, the
valid ones too. The portal is not changed.

**Diagrams updated:** none (no element of C1 to C4 moves); one table row of c4-code.md.

## 2026-11-26: PR #496 function manifests and the cluster calls they need (v0.13.0, first of the functions PRs)

**What changed**

- New component, C3e, **Functions, cluster side** (`internal/cloud/function`): Implemented, not wired. It renders
  and drives a serverless function on the sandbox provider's cluster: one `apps/v1` Deployment `fn-<16 hex>` in
  `fn-<project>`, Secret `<id>` (environment secrets), Secret `<id>-registry` (pull credentials) and ResourceQuota
  `proxcloud-function`. No route, job, chart object or BOM pin uses it: nothing in a running portal reaches this code.
- `internal/cloud/kamajik8s`: two calls, `SetScale` (a merge patch of a resource's scale subresource) and
  `MergePatchCore` (a merge patch of a namespaced core object).
- `internal/cloud/sandbox`: the provider's `functions` block (`FunctionsConfig`, `FunctionQuota`) and
  `FunctionWakeToken` on `Config` (no reader of the provider document fills them yet); the names functions share with
  the proxy and the chart (`LabelFunctionID`, `LabelFunctionTenant`, `FunctionRole`, `FunctionNamespace`); and the
  sandbox namespace code exported as `EnsureTenantNamespace`, `AfterBinding` and `TenantNamespaces`, which the
  sandbox service calls with `sb-` and its role exactly as before.
- `internal/cloud`: row type `FUNCTION`.
- Trust boundary, stated for the first time and not yet in force (the chart objects are a later PR): in a function
  namespace the portal's identity needs Deployments (get, list, create, patch, delete), the scale subresource
  (patch), Secrets (create, patch), pods (list), pod logs (get) and ResourceQuotas (create, patch). It reads no
  Secret, deletes none, watches nothing and reads no scale: the package's cluster interface has no such call, and a
  test fails when one is added.

**Why**

- v0.13.0 brings serverless functions from container images to the managed platform. This is the part every other
  functions PR builds against (the API, the proxy's function mode, the chart objects, the meter), so it lands first
  and alone.
- A function namespace carries the tenant label of a sandbox namespace on purpose: the pod policy (gVisor forced, no
  host access) and the egress guardrail select by that label, so they hold for function pods with no change. What
  keeps the two kinds apart is the namespace prefix and the role: sandbox lists read `sb-*` only, function lists
  `fn-*` only, and in a shared cluster the identity holds the sandbox role (exec, Sandbox kinds) in the first and the
  function role (Deployments, scale, write-only Secrets) in the second.
- Three rules that follow from where the pods run here: on machines shared by tenants. The image is pulled
  on every start also when it is named by digest: on a machine shared by tenants a cached private image would start
  for anyone who names its digest. No platform registry credential is copied into a function namespace, and the
  cluster interface cannot read a Secret. An image's registry must be a DNS name with two labels or more, because the
  pull is made by containerd on the machine, outside the pod's network policies, towards whatever host the customer
  writes.

**Diagrams updated:** c3-components.md (C3e, one table row). No diagram node and no arrow: nothing calls the
component yet, so the flow diagrams and c4-code.md are unchanged until the API and the proxy mode land.

## 2026-11-26: a node selector term with an empty key matches no node

**What changed:** no component, container, wire field or relation. One function of the cluster's load balancer
controller reads one kind of term differently.

- `cmd/lb-controller/main.go`, `parseSelector`: a term of `proxcloud.io/lb-node-selector` with `=` and no key
  (`=edge`) is kept under the key `""` where it was dropped. `selects` then answers false for every node, the
  Service is sent with an empty node list and gets `UnAvailableLoadBalancer`. Empty terms and an empty annotation
  are read as before.

**Why:** a selector made only of such terms parsed to an empty selector, which the turn reads as no selector
(`len(sel) > 0`), so every node was put behind the Service; the upstream controller matches no node. An existing
Service with such a selector loses its members at the controller's update (CHANGELOG, upgrade note).

**Diagrams updated:** none (no element of C1 to C4 moves).

## 2026-11-26: the platform BOM offers sandboxes (the switch of v0.12.0, #483)

**What changed:** no new container, component or relation: the ones of the two entries of 2026-11-22 and 2026-11-23
below ("dark") become reachable on a site. What moved is data the components read.

- `deploy/platform/platform-bom.yaml`: the component `sandbox` (cluster workload, wave 4, namespace
  `sandbox-system`, chart `proxcloud-sandbox` 0.1.0 at its published digest, `feature: sandbox`), and the platform's
  own cluster chart `pc-platform` from `proxmox-kamaji-cluster` 0.1.16 to 0.1.19 (`upgradeFrom` gains 0.1.16), the
  chart `tenantCharts.kubernetes` already names. `Platform installations` (C3) now takes `spec.sandbox` on a
  platform of this BOM, and its refusal on an older BOM names the release to upgrade to
  (`Installation.SandboxProblems`).
- `internal/platform/admin/platform_sandbox.go`, `applySandboxSite`: a `config.sandbox` block of another owner is
  refused also when it names no pool (it was overwritten; the trust boundary "a run writes only its own block" now
  holds for every block that is not empty).
- `deploy/templates/images.yaml`: the built-in template images of the Actions build of 2026-11-23 (run
  45167180286, commit `57e85c5`). On the platform path these digests are what the sandbox provider's templates and
  the chart's prepull name, and they move with a release only.

**Why:** the BOM pins are the switch the plan of v0.12.0 leaves for last: with them an operator who asks for
sandboxes gets them, and one who does not gets a platform that plans and renders as before. The cluster chart must
move with the sandbox chart because a sandbox node group needs a pool, an address range and DNS servers of its own,
which 0.1.18 added; 0.1.19 is taken so that the platform and the tenants are on one published chart (its one
change over 0.1.18 is the load balancer controller's watch, which a cluster with a kubeadm control plane does not
render). The move replaces no machine: for every previous BOM on chart 0.1.16 the full render of 0.1.19 is equal
object for object, with that release's values and with this build's.

**Diagrams updated:** `c3-components.md` (the `Platform installations` row: when the block is taken). No element
of C1, C2 or C4 moves.

## 2026-11-25: a pair's push-order test asks for the order across appliances only (CI on the release PR of v0.11.1-rc.5)

**What changed:** no component, container, wire field or behaviour of the product. One assertion of one unit test.

- `internal/platform/project/cloud_lb_udp_test.go`, `TestLBPairWithUDPKnowsItsHolder`: the loads of a change with a
  TCP and a UDP port are compared per appliance as a set. Each appliance loads HAProxy and the UDP service once,
  and the standby has loaded both before the appliance that holds the address is given either; which of the two an
  appliance loads first is no longer asked.

**Why:** `Handler.lbApplyPair` starts the two pushes of one appliance together since #454 and waits for both before
it goes to the next appliance, so the order across appliances is the product's and the order inside one is not.
The assertion listed HAProxy first on each, and the unit step of `go-test` failed on the release pull request of
v0.11.1-rc.5 when an appliance loaded its UDP service first. On unchanged `main` it failed 56 of 500 runs on two
busy CPUs and 20 of 20 with HAProxy's requests held back in the fake appliance; no other test of
`internal/platform/project` or `internal/cloud/pve` depends on an order between two pushes that are started
together (all 51 load balancer tests of `internal/platform/project` pass with either push held back).

**Diagrams updated:** none (no element of C1 to C4 moves).

## 2026-11-25: no UDP client is left unanswered when the UDP service stops and starts (CI on the release PR of v0.11.1)

**What changed:** no new component, container, listener, route or relation, and no new file on an appliance. One
support file of an appliance with a UDP listener, the script its UDP unit runs, does one thing more.

- `internal/cloud/pve/lblvs.go`: the script of `lvsFiles` (`/usr/local/sbin/proxcloud-lvs-net`) notes in `up`
  whether the nftables table was loaded before it loads it. When it was not (a start of the unit, or a reload behind
  a reload of nftables.service), it empties the kernel's connection table right after the load and before
  forwarding goes on (`flush()`: one netlink message from perl-base, the kernel's answer read), and says in one
  line which way it went: stdout for "emptied", stderr for "could not be emptied", both the unit's journal. A
  failed flush does not fail `up`. `up` also loads `nf_conntrack_netlink` by name beside the IPVS modules.
- `test/integration/lb_udp_stop_start_test.go`: the real-guest test that loops the four events 30 times each with
  clients at 5 and 50 datagrams a second, with its control (a flush that fails).
- `internal/cloud/pve/lbscript_test.go`: the script run as text (order of its steps, what it says), and what a
  push onto the script of v0.11.1-rc.4 writes and reloads (`testdata/lvs-net-v0.11.1-rc.4.sh`).
- `.github/workflows/test.yml`: the integration step of the `go-test` job may take 60 minutes where it had 40; the
  new test adds about 10.

**Why:** CI on the release pull request of v0.11.1 failed the real-guest test of the fix below at its step
"nftables.service restarted", about one run in twenty. The unit's stop deletes the nftables table, and with it the
input chain that fix added; connection tracking stays on for about 12 ms more, and a datagram in that moment is
tracked without the masquerade, which every later datagram of its client then refreshes. Every stop of the unit
was such a moment, and the product makes them by itself (the last UDP listener removed and one added again; the
unit's keepalived dying). What was weighed and what each showed in real guests is in `docs/cloud-integration.md`
("What CI on the release pull request of v0.11.1 found about UDP").

**Diagrams updated:** `c4-code.md`, the row of `RenderLVS` / `lvsFiles`. C1 to C3 are unchanged.

## 2026-11-25: the health read takes back the pass's marks for an appliance it could not read (lab drill of v0.11.1-rc.3)

**What changed:** no new component, container, listener, route, relation or row field. Inside one code element.

- `internal/platform/project/cloud_lb_pair_pve.go`: `lbUnreachable` now names three reasons, the health read's
  "it cannot be reached" and the pass's "its VM is stopped; starting it" and "it does not answer"
  (`lbReasonStarting`, `lbReasonNoAnswer`). `lbPairHealth` and `lbCorrectRoles` take any of them back, in the answer
  and in the row, when the read reaches the appliance and finds HAProxy serving, keepalived master or backup and,
  with a UDP listener, the UDP service serving. A pass's mark stays on an appliance whose row records other files
  than those of the balancer's configuration as it is now (`current` in `lbPairHealth`): it was down through a
  change, and a pass loads it.

**Why:** observation T2-o1 of the lab drill of v0.11.1-rc.3. After a failover the appliance the pass had to start
read `down` "its VM is stopped; starting it" and the balancer `DEGRADED` until the next pass after it was back, which
on a tenant's own pair is the next services sync. None of the three reasons says anything of what the appliance
runs, so the read that sees it serve can take them back; a reason the pass found stays the pass's.

**Diagrams updated:** `c4-code.md`, the row of `Handler.lbPairHealth` / `lbCorrectRoles`. C1 to C3 are unchanged.

## 2026-11-25: a UDP client that was sending before its listener existed is answered (lab drill of v0.11.1-rc.3)

**What changed:** no new component, container, listener, route or relation, and no new file on an appliance. The
nftables table of an appliance with a UDP listener holds one more chain.

- `internal/cloud/pve/lblvs.go`: `lvsFiles` writes the chain `lb-input` into `lvs.nft` (input hook, priority 150,
  after IPVS: a first UDP datagram from outside to this host that IPVS did not take is dropped before its
  connection entry is confirmed). `lvsServingFn` reads the chain back and answers 2 (`VRRPState.LVSDiffers`) for a
  table without it, so a pass loads the file again.
- `test/integration/lb_udp_before_listener_test.go`: the real-guest test of the three ways in, with its control.

**Why:** lab finding T2-F1 of the drill of v0.11.1-rc.3. A datagram that met the address before its virtual server
existed left a connection entry without the masquerade, every later datagram of the flow refreshed it, and the
member's answer went to the client's address by the tenant gateway: a client sending from one port got 0 answers of
2584 datagrams in 8 minutes after its listener was added, while the balancer read `ACTIVE`. The designs weighed and
what each showed in real guests are in `docs/cloud-integration.md` ("What the drill of v0.11.1-rc.3 found about
UDP").

**Diagrams updated:** `c4-code.md`, the row of `RenderLVS` / `lvsFiles`. C1 to C3 are unchanged.

## 2026-11-24: a changed UDP connection limit is applied, and UDP changes are taken quicker (drill of v0.11.1-rc.2)

**What changed:** no new component, container, listener, route or relation. An appliance with a UDP listener holds
one more file, and the portal keeps one more in-memory map. The rest is inside existing code elements.

- `internal/cloud/pve/lblvs.go`: `lvsDriftFn` (`lvsdrift()`: what the kernel's IPVS table holds differently from
  `lvs.conf`, as `ipvsadm` edit arguments) is part of `lvsServingFn`, whose answer for a
  table that holds every listener and differs is its own (2, `VRRPState.LVSDiffers`), apart from "not served" (1);
  `lvsSetFn` (`lvsset()`) runs the edits in `lvsApply` after the reload. `lvsHave` answers what
  each file hashes to and `PushLVS` writes the files that differ; `lvsApply` takes a push with any subset of the
  files, sets owner and mode on the ones that stay, and rolls back only a config it replaced. `RenderLVS` writes
  `warmup 0` beside `alpha`. `lvsFiles` gains `lvsDropIn`, `proxcloud-lvs.service.d/nftables.conf` (`PartOf`,
  `After`, `ReloadPropagatedFrom` nftables.service), which `lvssum`, `LVSHash` and `lvsRemove` cover.
- `internal/platform/project/cloud_lb_pair_pve.go`: `lbApplyPair` reads the appliances at once (before the pushes
  and after) and makes HAProxy's push and the UDP push of one appliance at once; an appliance at its first install
  keeps them in turn. An appliance whose UDP table differs from its config (`LVSDiffers`) is pushed again as one
  with a change to take, the standby first and not past an appliance that holds a push, and reads `up` with a
  change that waits, not `down`. `lbPlannedSwitch` (with `lbUDPMembersWait`) is the planned switch of `lbReplaceStep`: it
  waits for the peer's UDP members before it stops keepalived.
- `internal/platform/project/cloud_lb_cluster_pve.go`: `lbClusterConverge` leaves a mark in `Handler.lbChanged`
  before it asks for the cluster's lock, and the holder starts the next converge when it lets go with a mark left.
- `internal/cloud/pve/lbguesttest`: an `ipvsadm` stub that lists a table from files and records edits, and
  `Agent.Execs`. The wire fake of `internal/platform/project` answers `lvsHave`, a planned switch's stop of
  keepalived, and can hold a pass or make two pushes meet.

**Why:** the lab drill of v0.11.1-rc.2 (reports R3 and R2a). A connection limit changed on a UDP listener never
reached the kernel while the row read `ACTIVE` (R3-F2: keepalived 2.3.x rewrites a real server at a reload only when
its weight changed). A change was live after 14 to 44 s against an aim of 15 s (R2a-1: five files written for one
that differed, a random wait before a new member's first check, the UDP push behind HAProxy's reload, and a state
stored during a converge's last pass waiting for the controller's next send). A replace moved the address to an
appliance whose UDP table had no member yet (R3-F3). A restart of nftables.service left forwarding on without the
product's table until the next pass (R3-o5).

**Diagrams updated:** `c4-code.md`, the rows of `RenderLVS` / `Service.PushLVS` and of `Handler.lbApplyPair`. C1 to
C3: none (no element moves).

## 2026-11-24: a load balancer takes a change while the image's package manager runs (drill of v0.11.1-rc.2)

**What changed:** no new component, container, listener, route or relation. One relation gains a direction: the
health read of a pair may now write the balancer's row. The rest is inside existing code elements.

- `internal/cloud/pve/lb.go`: `lbReadyScript` asks "installed" before "a package manager runs"; `lbPkgSettledFn`,
  `lbPkgGateHAProxy` and `lbPkgGateKeepalived` open `haproxyReload`, `lbKeepalivedApply` and `lvsApply` with the
  same question, and `haproxyReload` answers "held" for a swap that failed while dpkg was at HAProxy's package.
  `lbBusyExit` is 75 (it was 3, which `keepalived -t` also answers). `ErrLBPackageBusy`, `ErrLBInstalling` and
  `LBHoldClass` name why a push was not taken. `lbNoSSH` masks sshd and opens the three install lines and the three
  applies. `PushHAProxy` and `PushPairHAProxy` also answer how many certificate files they wrote.
- `internal/cloud/pve/lbtls.go`: `lbCertPrepareScript`, a command before the agent's writes that makes each
  certificate file empty with mode 0600.
- `internal/platform/project/cloud_lb_pair_pve.go` (`lbApplyPair`): an appliance that cannot take a push holds it
  and the appliances after it wait (`lbHoldWindow`, `loadBalancer.HeldSince`); an appliance that serves its recorded
  config and waits for a change is `up` with a reason (`lbAppWaits`); `lbPairStatus` says what waits; one log line
  per push. `lbRetry` (with `Handler.lbRetries`) is the platform's own retry, started by `pveLBApply` and by
  `lbClusterConverge`. `lbPairHealth` reads the roles at the call and `lbCorrectRoles` writes them into the row; a
  later read that reaches an appliance marked "it cannot be reached" takes the mark back (`lbUnreachable`), and a
  read that reaches no appliance writes nothing.
- `internal/platform/project/cloud_lb_cluster_pve.go` (`lbClusterApply`): `lbClusterSvc.Served`, a digest of each
  Service as the holder last served it, keeps a Service ready while the holder waits for another change.
- `internal/cloud/pve/lbguesttest`: the stubs answer `pgrep` and `dpkg-query` from files, and the agent keeps the
  mode of a file that exists. The wire fake of `internal/platform/project` runs the ready check's text.

**Why:** the lab drill of v0.11.1-rc.2 (reports R3, R2b, R1, R4). The ready check answered "busy" for any running
apt, and Ubuntu's timers run on every appliance: a tenant's change was not served for 3 min 28 s (R3-F1), a pair that
served read `DOWN` for 29 s and its holder was pushed before its standby (R2b-1), no log line showed a push (R1-o1),
the health read was wrong for about 70 s after each failover (R2b-o2), sshd came back after a reboot (R4-o1), and a
new certificate file was 0666 for a moment (R3-o4).

**Diagrams updated:** `c4-code.md`, the rows of `Service.PushHAProxy` and `Handler.lbApplyPair`, and a new row for
`Handler.lbPairHealth` and `lbCorrectRoles`. C1 to C3: none (no element moves).
## 2026-11-24: PR #452, a deleting Service says its last word, and an address has its row at once

**What changed:** one field more on an existing wire (`PUT /lb/v1/state`), within protocol 2, and when two rows are
written. No new component, container, listener, credential or relation.

- `internal/cloud/lbgw/gateway.go`: `Request.Gone` and `Gone` (a uid and annotations): the Services the controller
  leaves out of the state because they are being deleted. `serve` decodes them apart from the state, as it does the
  certificates, so they do not count in the state's 64 KiB (`maxGoneBody`, 16 KiB of their own; `MaxGone`, 50 a
  request), checks each uid, drops them for a protocol 1 controller and hands them to `Portal.LBClusterState`,
  which takes one argument more. `annotations.go`: `GoneAnnotations` names what is sent of such a Service (the
  keep-address annotation).
- `cmd/lb-controller`: `turn` names the owned Services that are being deleted and still held in `req.Gone`, sends a
  request that names one whatever the compared state says, and lets go only of a Service the request named
  (`service.said`; one beyond 50 waits a turn). `gateway.put` sends a portal that answers `400` to a request with
  `gone` the request without it, before the step down to protocol 1 it already had. `turn` holds a `401` back
  from the Services while it is younger than `authGrace` (`controller.refusedSince`).
- `internal/platform/project/cloud_lb_cluster_pve.go`: `lbClusterKeepGone` reads a deleting Service's wish from
  `gone` first and from the stored state otherwise. `lbClusterApply` saves the row after `lbClusterDesired` when
  that changed it, before the pushes, and `lbAddressRows` (new) writes the `FLOATING_IP` row of each address the
  balancer holds that has none.
- `internal/platform/project/publicip_pve.go`: `FloatingIPRow` (new) is the row of one public allocation. It was the
  body of `syncjob`'s `floatingIPProvider.List`, which now calls it, so the sync and the pass make the same row.

**Why:** the lab drill of v0.11.1-rc.2. R2a-2: `kubectl annotate ... lb-keep-address=true` and `kubectl delete`
within a second gave the address back, because the controller's one turn for both left the Service out and the
portal read the wish from the state it had stored before. R2b-o5: a planned credential rotation put a Warning on
every Service. R2a-o1: the cluster page's kept list and `quota-usage` showed a deleted Service's address as the
Service's until the pass that removed it had pushed both appliances. R2a-o2: an address's `FLOATING_IP` row, which
lists and bills it, was written only by a provider sync.

**Diagrams updated:** none (no element of C1 to C4 moves). Text: [c2-containers.md](c2-containers.md) (the load
balancer gateway's row), [c4-code.md](c4-code.md) (`lbgw.Handler`, `Handler.LBClusterState`, `controller.turn`).

## 2026-11-24: PR #449, the platform tests pull each chart once (Q1-5)

**What changed:** no component, container, wire field, chart or behaviour of the product. Test support of
`internal/platformlife` and one step of the `go-test` job.

- `chartcache_test.go` (new): `ociChart` reads the OCI manifest a BOM pins by digest and the chart archive that
  manifest names, each from a directory of files named by their sha256 (`cachedBlob`) or, once, from the registry
  (`registryGet`: anonymous, by digest, with the bearer transport of go-containerregistry, which the module already
  uses). `cachedBlob` hashes what it returns at every use, cached or pulled, writes under a temporary name and
  renames. The directory is `proxcloud-test-charts` under `os.UserCacheDir()`, or `PROXCLOUD_TEST_CHART_CACHE`.
- `upgrade_chart_test.go`: `clusterChart` and `certManagerChart` take their charts from it (`pinnedChart`); they ran
  `helm pull` at every call. `helm template` reads the cached archive as it read the pulled directory.
- `.github/workflows/test.yml`, job `go-test`: `actions/cache` restores and saves that directory, keyed by the hash
  of `deploy/platform/**/*.yaml`.

**Why:** the upgrade drill of v0.11.1-rc.1 asked where about 3.96k downloads of `charts/proxmox-kamaji-cluster` came
from (lab report, "Answer to F"): not from a platform's ArgoCD, which pulls the chart about once a day, but from
these tests, thirteen pulls per `go test ./...`.

**Diagrams updated:** none (no element of C1 to C4 moves).
## 2026-11-24: the applied-state read proves the certificate files (#448)

**What changed:** no new component, container, listener or relation. The state read of a load balancer appliance
answers one thing more, and a push writes fewer files.

- `internal/cloud/pve/lbtls.go`: `lbCertStateFn` defines `certstate`, three commands that print the mode and owner
  of the certificate directory and of each file in it and each file's SHA-256. `lbCertFaults` holds that against
  the files a config names and answers which are missing, other bytes than the portal would write, or not root's
  alone, with a text that names a file by the start of its name.
- `internal/cloud/pve/lb.go` (`HAProxyServing`) and `lbpair.go` (`ReadVRRPState`, `VRRPState.CertFiles`) take the
  certificate files of the config and run `certstate` in the command they already send. Without a certificate
  the command is the one of before, to the byte.
- `internal/platform/project/cloud_lb_pve.go` (`lbApplyLocked`) and `cloud_lb_pair_pve.go` (`lbApplyPair`): a
  balancer in line whose certificate files are not as a push leaves them takes the existing branch that pushes
  again; on a pair only the appliance concerned, the standby first. An appliance of a pair is asked for the
  files only when its row records the config that names them: one with a change still to take does not hold a
  new certificate's file yet, and read as a fault that pushed the holder after the standby had refused the
  config (found in review, `TestLBCertificatesReachThePair`).

- `lbtls.go` (`pushCertificates`): the command that makes the directory private ends in `certstate`, and the push
  writes only the files `lbCertFaults` names. The order (certificates, then the config, then its check, swap and
  roll back) is as it was. Drill Q3-o2: every push wrote every file, about 0.6 s each through the guest agent,
  13.5 s for a change of a balancer with eleven certificates.

**Why:** drill Q3 of v0.11.1-rc.1 (Q3-1). HAProxy serves a certificate from memory, so a file truncated on the
appliance changed nothing: the row read `ACTIVE`, nothing pushed, and `haproxy -c` on the config in use answered 1.
HAProxy refuses the whole config at its next start, so a reboot would have taken every listener of the balancer
down, the plain ones too, until the next services sync. The config's hash covers the files' names, not their
bytes. The digest was chosen over `haproxy -c` because a file's name is the hash of the chain and not of the file,
the portal holds the bytes to compare with, and the same read says which file to write again, where a mode is
wrong and whether a valid file was exchanged for another; no digest is in a command line or a log.

**Diagrams updated:** none (c4-code.md: the rows of `lbtls.go`, `lb.go` and `lbpair.go`).

## 2026-11-23: what the upgrade drill of v0.11.1-rc.1 found in a pair's scripts

**What changed:** no new component, container, listener, credential, wire field or chart. The shell the portal sends
to a load balancer appliance, how a pass reads a pair, and how the tests run that shell.

- *The holder of a pair with a UDP listener (Q1-2).* `internal/cloud/pve`: `lbServingFn`, `lvsServingFn` and
  `lbWorkerFn` define `serving`, `lvsserving` and `worker` with a subshell as their body, and `ReadVRRPState` calls
  the first two in one: `lvsserving`'s loop variable `v` was the read's own answer to "holds the address", so a pair
  with a UDP listener read as held by neither appliance. `lvsApply` no longer ends at a failed
  `systemctl reset-failed` under `set -e`. `internal/platform/project/cloud_lb_pair_pve.go`: `lbApplyPair` sets an
  appliance's role and holder from the read it makes before the pushes, so `lbPushOrder` works on this pass's reads;
  `LBPushOrder` is that order for a caller that holds reads and no row (the real-guest test). New test support
  `internal/cloud/pve/lbguesttest`: a guest made of a directory and stub commands, on which a script of the
  product's runs as the text it is, and the guest agent API in front of it (`Guest`, `Agent`). The pair fake of the
  apply tests (`pairWire.stateRead`) answers the state read by running its script there.
- *The consoles' promise (Q1-1).* The hint for a cluster on an older controller (`ClusterLoadBalancer` in
  `KubernetesPage.tsx`, `ClusterLoadBalancerDialog` in `CloudProviderDetailPage.tsx`) and the tenant guide name the
  two kinds of Service the cluster's update changes. Text only.
- *One Warning for a named address that is not kept (Q1-3).* `lbClusterAddressEvents` asks "does the cluster keep
  it" before "does the Service have an address": the same text before and after the Service gets its pool address.
- *The WARN of a keepalived config changed by hand (Q1-4).* A pair's appliance row gains `keepalivedConfHash`, the
  hash of `keepalived.conf` alone as the appliance sums it (`keepalivedHash` stays the config with its support
  files). `lbApplyPair` compares the file's sum with it, not with the config it is about to push, and fills it in
  for a row of before the field whose keepalived is current. The field is in the row's JSON, as the other two
  hashes are.
- *A reload is no failed run of the track script (Q1-o1).* `lbPairFiles`: the track script asks HAProxy's master up
  to `lbWorkerTries` (4) times, 0.2 s apart, before a run fails; at a reload the master's socket refuses connections
  for a moment. The script is one of keepalived's support files, so their digest changes and every pair gets one
  keepalived push at the upgrade.
- *Files reach their place by a rename (Q1-o2).* `PushKeepalived` and `PushLVS` write every file as `<path>.new`;
  `lbKeepalivedApply` and `lvsApply` set owner and mode there and move each in (`lvsRemove` clears what a push left
  beside). The notify script writes `/run/proxcloud-lb.state` by a rename. `testdata/lb-pair-files.txt` is the
  golden of keepalived's support files: a change to it is a keepalived push to every pair.

**Why:** the drill's pair served and read `DEGRADED` for ever, and no Service made after its first UDP listener got
its address in its status. Every test read `ACTIVE`, because every fake wrote the read's answer itself: the one
place the script's text ran was the real-guest test, which read the holder before the first UDP push and after the
last one only. A row that is wrong by this is put right by the first pass that reads it, since the script is sent
with every read.
The other five are what the same drill saw beside it: a promise in both consoles that the upgrade notes
contradict, a Warning said twice in two wordings, a WARN line at every planned change, one failed run of the track
script at a reload on the appliance that holds the address, and a script file read empty.

**Upgrade:** an existing pair gets keepalived's five files and one reload of keepalived per appliance, the standby
first, at its first pass. `haproxy.cfg`, `keepalived.conf` and the UDP service's files are the same to the byte; the
track and notify scripts are the two files that changed.

**Diagrams:** none changed.
## 2026-11-23: the public addresses in use, in the quota read (#446)

**What changed:** no new component, container, listener or relation; no architecture impact. One read gains a
leg.

- `internal/platform/project/quota_usage.go`: `GET /project/{id}/quota-usage` answers `network` for a Proxmox
  project: `networks` and `floatingIps` as `{used, limit}`, and `addresses`, one row per public address with what
  holds it (`quotaAddresses`: a server, a balancer, a Service of a cluster with the cluster's name, a kept
  address, one being given back). `publicip_pve.go`: `PublicIPRepo.PublicForProject` lists what `CountForProject`
  counts, by the one filter both use.
- Tenant console: `QuotaOverview` (`quota-overview.tsx`, on the dashboard) shows a "Public addresses" tile and
  the list "Public addresses in use".

**Why:** drill Q0b of v0.11.1-rc.1 (Q0b-2). The `floatingIps` quota counts a balancer's address and every
Service address of a cluster, the quota read gave the limit with no figure in use, and the `FLOATING_IP` list was
empty: a project at five of five read "Quota exceeded for floatingIps: 5 in use" and had no page that showed the
five.

**Diagrams updated:** none.

## 2026-11-23: the first appliance of a pair serves (#446)

**What changed:** no new component, container, listener or relation. One appliance of a pair now runs keepalived
without a peer.

- `internal/cloud/pve/lbpair.go`: `RenderKeepalived` takes no `Peer` and renders `lbNoPeer` (`127.0.0.1`) in
  `unicast_peer`: the appliance is its own master, and its adverts, addressed to a loopback address, reach no
  other appliance (one a second goes to the tenant gateway alone, which drops it). A config with a peer is byte for
  byte what it was. `ReadVRRPState` runs the two "serving" checks in a subshell: the UDP check's loop variable was
  the one that held "holds the address".
- `internal/platform/project/cloud_lb_pair_pve.go`: `lbApplyPair` pushes keepalived to every running appliance,
  with its peer or none, and HAProxy only where keepalived is; a refused push is logged at WARN (balancer,
  appliance, which push; never the guest's words). `lbPushOrder`: an appliance keepalived never ran on comes after
  one it runs on.
- `internal/platform/project/cloud_lb_cluster_pve.go`: `lbClusterApply` states, for a cluster's pair with one
  appliance, that the platform builds the second one.

**Why:** drill Q0b of v0.11.1-rc.1. A cluster's pair is built one appliance per attempt, and the first one could
not serve until the second existed: keepalived was pushed only with a peer, and keepalived's files are what let
HAProxy bind an address. The Services showed an address that answered nobody for as long as the second appliance
took (9 min 14 s on the lab, without end where a node has no room).

**Diagrams updated:** none (no element or relation changed); `c4-code.md`, rows `lbApplyPair` and
`RenderKeepalived`.

## 2026-11-23: chart 0.1.19 offered to new tenant clusters, and the consoles' layer 4 view

**What changed:** no new component, container, listener or relation. The platform BOM pins cluster chart 0.1.19
for tenant clusters; the gateway's credential row gains one field and the consoles' read of a cluster's load
balancer three.

- `deploy/platform/platform-bom.yaml`: `tenantCharts.kubernetes` is `proxmox-kamaji-cluster` 0.1.19 (it was
  0.1.17). `pc-platform` stays on 0.1.16, and no component has `feature: sandbox`. Record only in every upgrade
  plan: the run writes the version on the Kubernetes provider.
- `internal/cloud/lbgw`: `Credential.Protocol`, the protocol a controller named at its last authenticated call.
  `Registry.Seen` takes it; `Handler.ServeHTTP` writes it with the last-seen time, and at once when it differs
  from the row's (a cluster that was bumped). `MintCredential` clears it.
- `internal/platform/project/cloud_lb_cluster_pve.go`: `LBClusterView` gains `ControllerProtocol`, `Protocol`
  (`lbgw.Protocol`) and `Certificates` (`LBClusterCertView`: the rows of `lbClusterCertRowsOf` that hold a
  certificate, by the id a listener names; public fields only).
- Tenant console: `ClusterServices` (`LoadBalancersPage.tsx`) shows each listener's protocol, the certificates of
  a port that ends TLS and the limit of a UDP check; `ClusterLoadBalancer` (`KubernetesPage.tsx`) names a
  controller below the portal's protocol. Operator console: `ClusterLoadBalancerDialog` names the protocol and the
  bump.

**Why:** v0.11.1 offers UDP, TLS from a Secret, the annotations and the watch, and all of it reaches a cluster
only through its controller. New clusters must get the chart that starts the watch, and an operator or a tenant
must be able to see that an older cluster still runs the controller of v0.11.0, instead of reading
`UDPNotSupported` on a Service after an upgrade that announced UDP. The certificates of a cluster's Services are
in no project's list, so the cluster's page is the one place that can show their expiry.

**Diagrams:** none changed; `c4-code.md` (the rows of the gateway's store and of what the consoles show) says the
fields.

## 2026-11-23: four review findings of the layer 4 work closed

**What changed:** four rules of the load balancer, each one an open finding of a review of #433 to #439. No new
container, listener, credential or wire field, and no chart change.

- `internal/cloud/lbgw/annotations.go`: `Internal` is true for every value of `proxcloud.io/lb-internal` that is not
  a false boolean (it was: a true boolean), and `InternalRefusal` (new) gives the reason and the message:
  `InternalNotSupported` for a true value, `InvalidAnnotation` with the value for one that is no boolean.
  `ServiceOptions` refuses with it, and `cmd/lb-controller` (`protocol1`, the Event of a Service that was not
  sent) follows through the same two functions.
- `internal/cloud/lbgw/tls.go`: `WantsTLS` is true when `proxcloud.io/lb-tls-secret` is there, whatever it holds
  (it was: when its value is not empty), and `CertProblem` answers an empty one first. `lbClusterTLS` therefore
  holds such a Service as it holds one whose Secret cannot be used, and `protocol1` leaves it out.
- `internal/platform/project/cloud_lb_cluster_pve.go`: `lbClusterConverge` runs `lbClusterPass` a second time, under
  the same hold of `lbc-<clusterId>`, when the stored state's digest is not the one its pass applied (`lbPasses`).
  Two passes at most per converge.
- Tenant console, `web/client/src/pages/network/LoadBalancersPage.tsx`: "Down after" of a UDP pool's health check
  enforces the API's rule (`pve.LBSpec.Validate`: fall 2 to 10, never 1) and says the reason; the configuration is
  not sent while it is broken.

**Why:** the annotation guards an address, and `"yes"` put a Service that was meant to be internal on a public one
with only a Warning (review of #435, finding 1). An empty TLS annotation gave a plain port on a port meant for TLS,
with no Event (review of #438, finding 4). A state stored during a pass waited for the controller's next send, about
11 s, which left the second of two quick changes near the plan's 15 s target (review of #439, finding 1). The
console sent a UDP pool's "Down after" 1 and showed the API's refusal afterwards (review of #433).

**Diagrams:** none changed; `c4-code.md` (the load balancer gateway's rows) says the rule.

## 2026-11-23: a Service's address kept for its cluster, and spec.loadBalancerIP (#440)

**What changed:** what happens to a Service's public address when the Service goes, and what a Service's
`spec.loadBalancerIP` does. No new container, listener or credential, and no chart change. Gateway protocol 2 gains
one optional field; a tenant cluster action is new.

- `internal/cloud/lbgw`: `Service.LoadBalancerIP` (protocol 2, optional; cleared for a controller of protocol 1).
  `ServiceOptions` keeps it as an IPv4 address or drops it with the Event `LoadBalancerIPIgnored`, which does not
  repeat the text. `KeepsAddress` reads `proxcloud.io/lb-keep-address`; the Event `KeepAddressNotServed` is gone.
  `State.KeepGone`: the UIDs of Services that left the state while they asked to keep their address.
  `MaxKeptAddresses` = 5.
- `internal/platform/project/cloud_lb_cluster_pve.go`: `lbCluster.Kept`, the addresses the cluster keeps.
  `LBClusterState` writes `State.KeepGone` (`lbClusterKeepGone`: the last state's Services that asked to keep, and
  its `KeepGone`, that are not in the new state and still hold an address in the row) and answers the Events
  `LoadBalancerIPIgnored` and `KeepAddressLimit` (`lbClusterAddressEvents`). `lbClusterDesired` moves the address
  of a Service that went to `Kept` when its UID is in `KeepGone` and fewer than five are kept, to `Releasing`
  otherwise; a Service without an address whose `LoadBalancerIP` is in `Kept` gets that address, with no
  allocation and no quota check. `lbClusterReleaseKept` moves one address from `Kept` to `Releasing` and starts a
  pass.
- `internal/platform/project/cloud_kamaji.go`: cluster action `RELEASE_LOAD_BALANCER_ADDRESS {address}` on
  `POST /api/v1/project/{pid}/cloud/{id}/action`.
- `cmd/lb-controller`: `readService` sends `spec.loadBalancerIP`; `protocol1` leaves it out; the controller's own
  `LoadBalancerIPIgnored` is said only to a portal that did not read the field (an answer without `ipMode`).
- Consoles: the tenant's cluster page lists the kept addresses with "Release" (a confirmation first); the
  operator's cluster dialog shows them.
- Diagrams: none (no element and no flow between elements changed). `c4-code.md`: the `LBClusterState` row and the
  consoles row.

**Why:**

- *The behaviour is upstream's, the names are the product's.* OpenStack's cloud controller manager
  (kubernetes/cloud-provider-openstack v1.37.1, `pkg/openstack/loadbalancer.go`): the annotation
  `loadbalancer.openstack.org/keep-floatingip` (:69) keeps the floating IP when the Service's balancer is deleted
  (`ensureLoadBalancerDeleted`, :2207-2221: the floating IP is deleted only when the annotation is not true and
  the controller created it, `deleteFIPIfCreatedByProvider` :2059-2075); `ensureFloatingIP` (:686-755) uses the
  floating IP the balancer has when it has one, and only otherwise reads `spec.loadBalancerIP`: a floating IP of
  that address with no port is attached (:747-751), one with a port fails the sync ("floating IP %s is not
  available", :753), and when none exists it tries to create one with that address (:758-802), which the network
  service allows to administrators by default. Per the owner's decision of 2026-11-23 no upstream name is read:
  the annotation is `proxcloud.io/lb-keep-address` only.
- *Where it differs, on purpose.* (1) A kept address belongs to the cluster that kept it, not to the project:
  `Kept` is a field of the cluster's own balancer row, and nothing else is looked up when a Service names an
  address. So a Service can never take an address of another cluster or project, nor a free one it picks, and
  there is no lookup whose answer could differ with whose the address is. Upstream attaches any free floating IP
  of the project. (2) A name that cannot be obeyed does not fail the Service: it is served on an address of the
  pool and told so, which is what v0.11.0 did for every `loadBalancerIP`. (3) Five kept addresses a cluster: each
  is billed and in the quota with no Service to show for it, so the number a forgotten annotation can cost is
  bounded.
- *Billed and in the quota without new code.* A kept address stays a row of `pvePublicIp` owned by the balancer
  (`LBAddressOwner`). The quota counts those rows (`PublicIPRepo.CountForProject`), the meter makes a
  `FLOATING_IP` row of each (`syncjob/pve_meter.go`), and the balancer's delete releases every row of the owner
  (`lbDestroy`), so the cluster's release gives the kept addresses back with the rest.
- *The wish is carried in the state, not read off the row.* The request that drops a Service is the last one the
  portal gets about it: the controller removes its finalizer after that answer. A pass does not run for every
  request (one is skipped while another runs), so "the row's Service had the annotation at the last pass" would
  lose an address when the annotation is set and the Service deleted between two passes. `LBClusterState`
  therefore reads the annotation off the state it replaces and carries the UID until the row no longer lists the
  Service.
- *The release goes through `Releasing`.* The pass that kept an address may not have reached both appliances; an
  address returns to the pool only when no appliance holds it (`loadBalancer.settled`), as a Service's does.
- *No chart change, protocol still 2.* The field is optional and additive; protocol 2 was not released before this
  change. A controller of v0.11.0 (protocol 1) sends neither the field nor annotations: its Services keep nothing
  and name nothing, as before.

**Security:** the new tenant action changes one row of the caller's own project: the cluster's credential row
names the project, and an address that is not in that cluster's `Kept` is answered 404 whatever it is. The Events'
texts carry the address the Service named only once it parsed as IPv4.

**Files:** `internal/cloud/lbgw/gateway.go`, `annotations.go`, `store.go`, `annotations_test.go`;
`internal/platform/project/cloud_lb_cluster_pve.go`, `cloud_kamaji.go`, `cloud_lb_cluster_integration_test.go`,
`cloud_lb_cluster_keep_integration_test.go`; `cmd/lb-controller/main.go`, `protocol2_test.go`;
`web/client/src/pages/platform/KubernetesPage.tsx`, `web/client/src/pages/network/LoadBalancersPage.tsx`,
`web/client/src/mocks`, `web/client/e2e/kubernetes-load-balancer.spec.ts`;
`web/admin/src/pages/system/CloudProviderDetailPage.tsx`, `web/admin/e2e/k8s-load-balancer.spec.ts`;
`docs/managed-k8s.md`, `docs/api.md`, `docs/architecture/c4/c4-code.md`, `CHANGELOG.md`.

## 2026-11-23: the load balancer controller watches Services, Nodes and the Secrets Services name

**What changed:** when a cluster's load balancer controller takes a turn. No new container, listener, credential or
data flow: the controller's requests to the tenant API server gain three long ones (watch streams), on the connection
path and with the kubeconfig it already has, and its requests to the gateway become fewer. Cluster chart 0.1.19.

- `internal/cloud/kamajik8s/watch.go` (new): `Client.WatchServices`, `WatchNodes`, `WatchSecret` over `watch` and
  `stream`. A raw watch over HTTP, no `k8s.io` library: `?watch=1&allowWatchBookmarks=true&timeoutSeconds=300`, resume
  at the last resourceVersion, a new start after `410 Gone` in either of its forms, a call to the caller for every
  event that is not a bookmark and for every end of a stream, 1 s between streams and a wait that doubles to 30 s
  while the API server says nothing. A client of its own without an overall time limit (the stream is the body), with
  limits on the dial, the handshake and the first answer. Of an event only the type, the resourceVersion and a
  Status code are decoded: a Secret's data passes through the decoder and is kept nowhere.
- `cmd/lb-controller`: `controller.run` (a turn 1 s after a change, the unchanged state every 30 s, `-interval`
  while a turn left something open or failed), `changed` (a watch asks for a turn; its failure is logged once),
  `follow` (one watch per TLS Secret the Services of the turn name, by name, at most `lbgw.MaxClusterCerts`, ended
  when nothing names the Secret). `turn` keeps the state the portal last answered and that answer: an equal state
  is not sent again before the resync, except once, `-interval` after a state that changed (`controller.again`):
  the portal answers a new state before its pass over the appliances, so only the second answer is the pass's. New flag `-watch`, off by default, so the image behaves under charts 0.1.17
  and 0.1.18 as before except that an unchanged state is sent every 30 s instead of every 10 s.
- `deploy/charts/proxmox-kamaji-cluster` 0.1.19: `templates/lb-controller.yaml` starts the controller with
  `--watch=true`. No RBAC (the tenant's admin kubeconfig, as before) and no NetworkPolicy rule (the same API server
  and port). Not tagged and not pinned by the platform BOM in this change.

**Why:** the plan for v0.11.1 wants a Service or node change live within 15 s on a built pair; the poll alone took up
to 10 s before the portal heard of it, and sent the state of every cluster six times a minute whether it changed or
not. A watch as a trigger for the existing full list keeps the property the controller was built on: a request
never comes from a half-filled cache. client-go's informers would give a cache this design does not want and would
be the first `k8s.io` library of the module.

**Security:** the controller now holds a watch on each Secret an owned Service names. It is a watch of one name in
the Service's namespace, never of a namespace's Secrets, so the rule of the TLS change holds: the controller reads
only the Secrets Services name. The events of that watch carry the Secret, which is not decoded.

**Diagrams updated:** none (no element or relation is new); `c4-code.md` gains the row of `controller.run` and the
watch, and the controller's row says when a turn comes.

## 2026-11-23: TLS on a cluster's balancer from a Service's Secret

**What changed:** a Kubernetes Service can end TLS on the cluster's balancer with the certificate of a Secret it
names. One new data flow: a tenant's TLS Secret (certificate and private key) leaves the tenant cluster, through the
cluster's load balancer controller and the gateway, into the portal's `lb_certificates` and from there onto the
cluster's appliances. No new container, no new listener, no new credential, no chart change.

- `internal/cloud/lbgw/tls.go` (new): the three annotations `proxcloud.io/lb-tls-secret`, `lb-tls-ports`,
  `lb-backend-protocol` (own names only, as decided on 2026-11-23); `CertRef` (a Secret's name and `SecretHash`, or
  the code of why it cannot be used), `CertificateData`, `TLSSecretNames`, `CertProblem`, `Options.EndsTLS`.
  `gateway.go`: protocol 2 gains `Service.certificates`, `Request.certificateData` and `Answer.needCertificates`
  (protocol 2 is not released yet, so it has no second number); the state's part of a body keeps 64 KiB and the
  certificates that were asked for are measured apart (`maxCertBody`); a body that holds a key gives a decode error
  that names nothing of it; at most 4 certificates a Service and 16 a cluster.
- `cmd/lb-controller`: `controller.certificates` reads the Secrets (GET by name, the Service's namespace, type
  `kubernetes.io/tls`, never a list or a watch; the reach is K11 of the plan), and `turn` sends a Secret in a second
  request only when the answer asked for its hash. `protocol1` leaves a Service that asks for TLS out of the request
  for an older portal. `kamajik8s.Client.GetSecret` is the read.
- `internal/platform/project/cloud_lb_cluster_tls.go` (new): `lbClusterTLS` (which Services are stored as sent,
  which stay as they were, which get no address, which hashes are asked for), `lbClusterTakeCerts` (the upload
  check of `pve.CheckLBCertificate`, the seal under `lbc:<clusterId>`, the audit event with the Secret's name and
  the public fingerprint), `lbClusterCertNames`, `lbClusterPruneCerts`. `cloud_lb_cluster_pve.go`:
  `LBClusterState` takes the certificates, `lbClusterServiceSpecTLS` makes `https` and `tls` listeners,
  `lbDropState` removes the rows. `cloud_lb_certs.go`: `lbApplyCerts` opens a cluster balancer's certificates under
  the cluster's owner name.
- Tests: `TestCertificatesThroughTheGateway`, `TestTLSAnnotations`, `TestTLSSecretNames` (lbgw);
  `TestTLSFromASecret`, `TestTLSServiceAndAPortalOfProtocol1` (controller, through the real gateway handler);
  `TestLBClusterServicesEndTLS` with the golden `haproxy-tls-k8s.cfg`, which `TestLBApplianceTLS` hands to the
  HAProxy of both images; `TestLBClusterStateConverges/TLSFromSecret` (PostgreSQL and the pair's wire fake).
- Diagrams: none redrawn; `c2-containers.md` (the gateway row and the load balancer row) and `c4-code.md` (a new
  row, and the `lbgw` row) say it in words.

**Why:**

- The plan's PR 5 of v0.11.1 ("complete layer 4"): the upstream controller ends TLS from a reference into its
  cloud's secret store, which this product does not have. A Secret of the Service's namespace is what an Ingress
  uses, and what cert-manager renews.
- **Hashes each turn, the Secret once (K10).** The controller sends its whole state every 10 s. Sixteen private
  keys in each of those requests would be the most sensitive thing the gateway sees, 8640 times a day per cluster,
  for a value that changes a few times a year.
- **The portal computes the hash and takes only what a Service names.** A controller cannot file a certificate
  under another one's hash, and what the portal stores is bounded by what the cluster's Services ask for.
- **A row of the cluster, not of the project.** A project's certificates are its members' to list, name on a
  listener and delete. A Secret's owner did not put it there: the row is bound to the cluster (owner and seal) and
  no project route reaches it.
- **The Service stays as it was when its Secret fails.** A refusal gives a Service's address back, and serving the
  port without TLS would put what the pods answer in the clear on a public address. Neither is what a deleted or
  mistyped Secret should do; the upstream controller's failed sync leaves its balancer as it was, too.
- **The same on a rollback of the portal:** a v0.11.0 portal would serve the port without TLS, so such a Service
  is not sent to it and loses its address until the portal is upgraded again. Said in the guide and the changelog.
- **No dedicated identity for the controller yet (K11).** It holds the tenant's admin kubeconfig, as the CSI
  controller does; RBAC cannot say "the Secrets a Service names" in any case. The limit is in the code and its
  tests, and the guide lists the rights an identity of its own would need.

**Files:** `internal/cloud/lbgw/tls.go`, `tls_test.go`, `gateway.go`, `annotations.go`, `store.go`;
`cmd/lb-controller/main.go`, `tls_test.go`; `internal/cloud/kamajik8s/client.go`;
`internal/platform/project/cloud_lb_cluster_tls.go` and its two tests, `cloud_lb_cluster_pve.go`,
`cloud_lb_certs.go`; `internal/cloud/pve/testdata/haproxy-tls-k8s.cfg`; `test/integration/lb_tls_test.go`;
`docs/managed-k8s.md`, `docs/data-model.md`, `CHANGELOG.md`.

## 2026-11-23: only the product's own annotation names are read

**What changed:** the owner decided on 2026-11-23 that the product defines its own annotation names and keeps no
upstream alias. This supersedes, in the two entries below, everything that speaks of an alias, of "the two prefixes"
and of "either name". No container, no trust relation, no field of the protocol changed; the same pull request.

- `internal/cloud/lbgw/annotations.go`: the table reads `proxcloud.io/lb-<knob>` and nothing else. `AliasPrefix`
  (`loadbalancer.openstack.org/`), the `aliases` map and the rule "the own name wins" are gone; `knobs` lists the
  fifteen names that are read. `SentAnnotation` is the prefix `proxcloud.io/lb-` alone. `InternalAnnotation` is
  `proxcloud.io/lb-internal` (it was `service.beta.kubernetes.io/openstack-internal-load-balancer`): `"true"` refuses
  the Service (`InternalNotSupported`, text `InternalMessage`), a value that is no boolean is named in
  `InvalidAnnotation`. `proxy-protocol`: `true` is version 2, `v1` and `v2` pick one; the second meaning of `true`
  went with the alias. The special case for `timeout-tcp-inspect: "0"` went too: under the product's prefix that
  name is one more unknown name.
- `cmd/lb-controller`: `readService` sends a Service's annotations of the prefix `proxcloud.io/lb-` and no other;
  `protocol1` and the turn's Event for a Service that was not sent read the internal request under its new name.
- Tests: `TestEveryAnnotationByItsName`, `TestOnlyTheOwnPrefixIsRead` (lbgw), and in the controller's tests a
  Service with annotations of another prefix through the real gateway handler: nothing of them is in the request,
  no Event, and the Service keeps its public address. The two golden files are unchanged: the Services that render
  them carry the same options under the product's names (`proxy-protocol: v1` where the alias's `true` stood).
- Diagrams: none. `c4-code.md` (the `lbgw` and `cmd/lb-controller` rows) says the same.

**Why:**

- *One name per knob.* An alias is a second public interface to keep for ever: its meaning is set by another
  project's release notes, and one value already meant something else under it (`proxy-protocol: "true"`, version 1
  upstream, version 2 here since v0.11.0). The product is not that cloud's controller and does not carry its names;
  what it keeps is the behaviour (the knobs, their values, the Events), which is what the owner asked for.
- *Other prefixes are not the load balancer's business.* With no alias there is no reason to send, count or name an
  annotation of another prefix: nothing of a Service leaves the cluster but what the table can read, and a Service
  that carries another controller's annotations gets no Event about them every time it changes.
- *The internal request moves to the product's name, and the upstream one is not recognised.* This is the one
  consequence with a cost, and the guide says it in so many words (differences 16 and 17, and the bullet in bold): a
  manifest that carries only `service.beta.kubernetes.io/openstack-internal-load-balancer: "true"` is served with a
  **public** address here. Recognising that single upstream name "for safety" would be an alias again, and the
  decision was none. v0.11.0 did not read it either, so no cluster that exists changes behaviour; what changes is
  against this pull request's earlier state, which was never released.
- *The values keep upstream's spellings.* `ROUND_ROBIN`, `LEAST_CONNECTIONS`, `SOURCE_IP` and `-1` are still read
  under the product's names, so renaming a manifest is a change of keys by the guide's table and of one value
  (`proxy-protocol: "true"` becomes `v1`).
- *A table by short key.* The guide maps upstream's short key (the part after the `/`) to the product's name. The
  upstream prefix is written out only in this file.

**Files:** `internal/cloud/lbgw/annotations.go`, `annotations_test.go`; `cmd/lb-controller/main.go`,
`protocol2_test.go`; `internal/platform/project/cloud_lb_cluster_pve_test.go`,
`cloud_lb_cluster_integration_test.go`; `docs/managed-k8s.md`, `docs/architecture/c4/c4-code.md`, `CHANGELOG.md`.

## 2026-11-23: annotations that cannot be read, the step-down per request, a selector's spaces

**What changed:** three findings of the review of the change below, in its own pull request. No container, no trust
relation, no field of the protocol changed.

- `internal/cloud/lbgw/annotations.go`: `Read` is what both sides read of a Service's annotations: the names of the
  two prefixes and the internal one, with a value of at most `MaxAnnotationValue` (256) characters. `ServiceOptions`
  no longer refuses a Service for a value that is too long, for more than 32 annotations or for a name that is not
  the load balancer's: the first is not obeyed and named in the `InvalidAnnotation` Event, the count is no limit
  (`maxNamed`, 32, is how many names the `AnnotationNotSupported` Event lists before it counts), the third is not
  looked at. The internal annotation is read first and still refuses. The forwarded-for header asked for together
  with PROXY no longer refuses either: PROXY holds, the header is not added, and the `InvalidAnnotation` Event names
  the annotation. Of the annotations, the internal one alone refuses a Service now.
- `internal/cloud/lbgw/gateway.go`: the refusal of a body over 64 KiB says what stays and what to do; it reaches
  every Service as an Event.
- `cmd/lb-controller`: `gateway.put` sends the whole request every time and the request of protocol 1 only after an
  older portal's `400`, for that request; the `peer` it remembered is gone. `readService` sends a value over the
  limit cut to one character more, after the spaces around it are dropped (the portal's readers drop them, and the
  cut must not take the `true` off an internal annotation that came with spaces before it), and reads the node
  selector through `lbgw.Read`. `parseSelector` drops the spaces around `=` too.
- Diagrams: none. `c4-code.md` (the `lbgw` and `cmd/lb-controller` rows) says the same.

**Why:**

- *An address must not be lost over an annotation nobody can read.* v0.11.0's controller read one annotation, so a
  Service could carry any others of the two prefixes. Refusing such a Service at the cluster's upgrade took it out
  of the state, and its address went back to the pool. Only the internal annotation is worth that: obeying it
  halfway would publish a Service that asked not to be.
- *A pair that contradicts itself is not worth an address either.* The entry below counted the forwarded-for
  header together with PROXY as the second real refusal, "as OCCM refuses it". OCCM does not give anything back for
  it: `loadbalancer.go`:1627-1631 returns an error, the sync fails, and a balancer that exists keeps its address and
  its listeners. A gateway refusal takes the Service out of the state. And the pair is what an upgrade can meet:
  v0.11.0 obeyed `proxcloud.io/lb-proxy-protocol: "true"` and read no alias, so a manifest that came from a cluster
  with OCCM could carry `x-forwarded-for` beside it and was served with PROXY. It still is. PROXY is the one kept
  because it is the one such a Service already has, and because the header would turn its TCP ports into HTTP
  listeners. What differs from OCCM is a new Service with both: it gets an address here (the fifteenth difference
  in the guide).
- *No limit on the count.* The table has 14 knobs under two names: it looks up at most 30 names, whatever else is
  there. A limit of 32 could only pick which annotation the table knows to drop, by the order of names. What the
  count costs is the size of the request, which has its own limit, and the length of the Event, which is capped.
- *The cut value.* Kubernetes takes 256 KiB of annotations on one object. One long value under a load balancer
  name would take the whole cluster's state over 64 KiB, and the gateway would refuse all of it. The controller
  cannot drop the annotation (the portal is the one that says what is not obeyed), so it sends 257 characters: still
  too long, so the portal names it. Both sides call `Read`, so a node selector the portal says it does not obey is
  not applied by the controller either.
- *The body limit stays.* 50 Services with 20 ports and 100 source ranges each never fitted 64 KiB; annotations
  add to that. The limit is the bound on what a cluster's credential can make the portal read and store. Over it
  nothing is stored, so nothing is released, and the Event says so.
- *The step-down is per request.* Remembering that the portal was old made the first request to a portal that came
  back the short one: for one turn it stored Services without their PROXY version, selected nodes and affinity, and
  converged to that. Now nothing is remembered. The cost is on the old portal only: its `auditChange` audits a
  refusal when it differs from the last answer, and a refused request followed by an accepted one differs every
  turn, so a cluster whose Services use protocol 2 writes one audit event a turn while the portal is rolled back. A
  request with nothing of protocol 2 is not refused, and a refusal that is the same without those fields is not sent
  twice. The way out of that cost, if a rollback ever lasts, is a mark on the short request that the newer portal
  refuses; it needs a change of the protocol and was left out.
- *Spaces around `=`.* cloud-provider-openstack v1.37.1 `pkg/util/util.go`:73-94 (`StringToMap`, called from
  `pkg/openstack/loadbalancer.go`:467-470) trims each term and nothing else: `" k1=v1, k2 "` is its own test, and
  `pool = edge` gives the key `pool ` and the value ` edge`, which `matchNodeLabels` (:2360-2373) finds on no node.
  The review read this as upstream trimming around `=`; it does not. The trim is kept as a difference on purpose,
  the fourteenth in the guide: a label's key and value hold no space, so the term has one meaning, and every
  selector that matches nodes upstream matches the same nodes here. A term with an empty key (`=x`) is still dropped
  here, where upstream keeps a key no node has.

## 2026-11-23: gateway protocol 2, UDP and the layer 4 annotations from Services

**What changed:** no new container, no new trust relation. The one call between a cluster's load balancer controller
and the portal carries more, in both directions, and the portal reads what a Service's annotations mean.

- `internal/cloud/lbgw/gateway.go`: `Protocol` 2, `MinProtocol` still 1, `ProtocolUDP`. `Service` gains
  `annotations`, `sessionAffinity`, `sessionAffinityTimeout` and `nodes`; `ServiceStatus` gains `ipMode` and
  `events`. Every new field is optional. `CheckService` takes the controller's protocol: the key of a port is
  (protocol, port), UDP is served only for protocol 2, SCTP is `ProtocolNotSupported`.
- `internal/cloud/lbgw/annotations.go` (new): `ServiceOptions`, the table of `proxcloud.io/lb-<knob>` and its
  `loadbalancer.openstack.org/<alias>`, the Events (`AnnotationNotSupported`, `InvalidAnnotation`,
  `LoadBalancerLbMethodUnknown`, `KeepAddressNotServed`) and the refusals (`InternalNotSupported`, the forwarded-for
  header together with PROXY).
- `internal/platform/project/cloud_lb_cluster_pve.go`: `lbClusterServiceSpec` maps a Service and its options to
  listeners and pools: UDP ports to `udp` listeners and pools (`pve.RenderLVS`), the method, the limit, the
  timeouts, the PROXY version, the affinity, the check's figures, the Service's own nodes. The size check of a
  config also measures the LVS file.
- `cmd/lb-controller`: sends the annotations of the load balancer's names as they are, the affinity and the nodes a
  node selector picks; upstream's node rule; upstream's Events and the portal's; the `ipMode` the portal answers;
  the request of protocol 1 for a portal that answers protocol 1.
- Diagrams: none redrawn. `c2-containers.md` (the gateway row) and `c4-code.md` (the `lbgw` and `cmd/lb-controller`
  rows) say what the call carries.

**Why:** v0.11.1 is to be a complete layer 4 balancer and its Kubernetes controller is to behave like OpenStack's
(Octavia with the OpenStack cloud controller manager), which is what tenants' charts are written for.

**Why these choices:**

- *The annotations are read by the portal.* A controller is never re-pinned by itself (C12): a cluster keeps the
  controller image it has. With the table in the portal a new knob ships with the portal; the controller's part is
  to send annotations it does not understand. The one it reads is the node selector, which needs the nodes' labels,
  and it sends the result (addresses) so the portal still counts only the cluster's own workers (C11).
- *Events and ipMode in the answer.* The same reason: what is not obeyed, and whether the address is a `Proxy`
  one, follows from the table. The gateway computes both from the request, so nothing new is stored.
- *UDP only for protocol 2.* A UDP Service of a cluster made on v0.11.0 stands pending today. Serving it at the
  portal's upgrade would hand out a public address, billed and counted in the quota, that nobody asked for since.
  The condition is one line of `checkService`.
- *An alias only where the meaning is the same.* The cost of the OpenStack names is a table; the risk, a name that
  means something else here, is closed by aliasing only identical meanings (cloud-provider-openstack v1.37.1
  `pkg/openstack/loadbalancer.go`:61-107, :467-542, :2345-2373) and by naming every other annotation in an Event.
  The one value that differs is the PROXY header's `true` (version 2 under the own name since v0.11.0, version 1
  under OpenStack's), and the guide says so.
- *A value that is not understood is not obeyed, and the Service is served.* A gateway refusal takes a Service out
  of the state, and its address goes back to the pool: too much for a typing mistake in a timeout. The two real
  refusals are a request the balancer cannot honour at all (an internal address) and one that contradicts itself.
  (Superseded the same day, entry above: the pair that contradicts itself is not obeyed and no longer refuses.)
- *A protocol 1 state renders as before.* `lbClusterServiceSpec` writes no field for an option at its default, a
  TCP listener still names no protocol, and a UDP pool has a name of its own (`-udp`: Kubernetes gives a TCP and a
  UDP port of one number the same node port). So no cluster's balancer is reloaded by this change.
- *Upstream's node rule, with our first-Ready rule on top.* `k8s.io/cloud-provider`
  `controllers/service/controller.go` at `e951bd6`, :1002-1049: not deleted, the exclusion label read with
  `strconv.ParseBool`, not tainted `ToBeDeletedByClusterAutoscaler`; Ready is not in the set. The first-Ready rule
  of v0.11.0's drill (N3-8) stays for a node the balancer does not have yet, because HAProxy 3.0 starts a new member
  as up.
- *The controller steps down for an older portal.* The gateway decodes strictly, so a portal rolled back refuses
  protocol 2's fields with 400 for every Service of the cluster. The portal names its protocol on every answer; the
  controller sends protocol 1's request from the next turn on, without the Services that set the internal
  annotation: that portal reads no annotation and would give them a public address. (Superseded the same day, entry
  above: in the same turn, and for that request only.)

**Not in this change:** TLS from a Service's Secret, the watch (the controller still polls, `-interval`), keeping a
Service's address (`lb-keep-address` is read and answered with an Event), a chart change, the consoles and the
tenant guide.

**Files:** `internal/cloud/lbgw/gateway.go`, `annotations.go`, `annotations_test.go`, `gateway_test.go`;
`internal/platform/project/cloud_lb_cluster_pve.go`, `cloud_lb_cluster_pve_test.go`,
`cloud_lb_cluster_integration_test.go`; `internal/cloud/pve/testdata/lb-k8s-services.cfg`, `lvs-k8s-services.conf`;
`cmd/lb-controller/main.go`, `protocol2_test.go`; `test/integration/lb_udp_test.go`; `docs/managed-k8s.md`,
`CHANGELOG.md`.
## 2026-11-23: the managed platform registers its sandbox provider and fences its machines (dark)

**What changed:** no new container. Two new relations and one changed trust boundary.

- **Platform run to the provider rows.** `internal/platformlife/sandbox_provider.go` (new): a run writes the
  sandbox settings of its own Proxmox provider row (`Runner.SandboxSite`, implemented by
  `admin.Handler.PlatformSandboxSite` in `internal/platform/admin/platform_sandbox.go`: `config.sandbox`,
  `config.network.sandboxCidrs`, `secret.sandboxKubeconfig`, never over a block of another owner) and registers a
  sandbox provider, DISABLED (`SandboxProviderBody`, through the existing `Runner.Register`). `ProviderIDs.Sandbox`
  and `Status.SandboxAttach` record it. `AdoptProvider` never gives a sandbox provider its status back, and on an
  adopted row it rewrites `config.sandbox.mode` and `domain`, which follow the settings (`providerOwned`).
- **Platform run to the sandbox cluster.** With `separate` the run reads the admin kubeconfig Kamaji keeps for
  `pc-sandbox` on the platform cluster, uses it for two reads (the token Secrets of the chart's identities) and one
  write (the proxy's certificate Secret), and stores it nowhere.
- **Provider sync to the sandbox machines.** `internal/cloud/pve/sandboxfw.go`: `SandboxFirewall` gains `Bridge`,
  `VLAN` (the machines' NIC on the platform network, no vnet lookup) and `Peers` (the shared rule set);
  `RemoveSandboxFirewall`. `internal/cloud/syncjob/{sandboxfw,sandboxgate}.go`: the provider's new keys, and on a
  shared cluster a RuntimeClass read ahead of the fence gate (`checkSandboxClass`).
  `internal/platform/externalservice/proxmox.go`: `PVESandbox.{Owner,Mode,Bridge,VLAN,Peers,Deny}`.
- **Portal to a shared cluster.** `internal/cloud/sandbox`: `Config.Shared`; the service binds
  `proxcloud-sandbox-namespace` in each `sb-<project>` namespace and lists across projects namespace by namespace;
  `CheckNetworkGuard` reads the sandbox group's Nodes alone. `kamajik8s.Client.GetClusterScoped` (new).
- `deploy/embed.go` embeds `deploy/templates/images.yaml` (the API image copies it): the run resolves template
  images by digest in Go, where the installer resolves `pin:<name>`.
- `internal/platform/pricing/billagg.go`: `ScaleUpItems` sums the sandbox items that round to 0.00 per project.
- `web/admin/src/pages/platform`: the Sandboxes block of the settings and the sandbox provider on the Ready card.
- Diagrams: none redrawn. `c3-components.md` names the two files in "Platform installations" and "Platform runs".

**Trust boundaries, as they are now:** with `shared`, the sandbox machines are inside the platform cluster's trust
boundary on the network (a Cilium peer) and outside it for the portal (its identity there is held to `sb-*`
namespaces by RBAC and admission policies). The VM firewall is the boundary between a sandbox machine and
everything else on the platform network; it is written by the portal token, selected by pool alone, and enforced
by Proxmox only while the datacenter firewall is on, which the Check now reads. The provider's sandbox kubeconfig
(Nodes read and patch) and the sandbox provider's kubeconfig rest sealed in their provider rows, as the tenant
providers' do.

**Why:** the sandbox group or cluster a run builds (2026-11-22) ran nothing until the portal fenced its machines
and held a provider for them. Nothing of it is offered: no BOM pins the sandbox chart.

## 2026-11-23: TLS termination and certificates on a load balancer (#434)

**What changed:** no new container. One new trust relation and one new store: the portal now holds tenants' TLS
private keys and writes them to load balancer appliances.

- `internal/cloud/pve/lbtls.go` (new): `CheckLBCertificate` (the checks of an upload and the PEM file an appliance
  gets, the key written out as PKCS #8), `haproxyTLS` (three lines of `global`, present only when a listener ends
  TLS), `lbBindTLS` (`ssl crt <file> ... [alpn h2,http/1.1]`), `LBCertFile`, `Service.pushCertificates` (directory
  made 0700 and proven, files written inside it under a temporary name, 0600 proven, moved in place) and
  `lbCertPrune` (run by the config's apply after the new config is served).
- `internal/cloud/pve/lb.go`: `lbNotServed` is gone, `tls` and `https` render (`lbFrontendMode`, `renderHAProxy`);
  `LBListener.CertFiles` (the platform's, cleared by `Validate`); `PushHAProxy` and `PushPairHAProxy` take the
  certificate files and write them before the config; `https` sets `X-Forwarded-Proto`.
- `internal/platform/project/cloud_lb_certs.go` (new): the collection `lb_certificates` and its four routes under
  `/api/v1/project/{id}/certificates`; the blob sealed with `textcrypt.BlobKeys` (the key the mail outbox already
  uses), additional data = project id and certificate id; `lbResolveCerts` at `UPDATE_CONFIG` and at every apply
  (`lbApplyLocked`, `lbApplyPair`); project teardown deletes the rows.
- `cmd/api/main.go`: `SetLBCertificates(pg.C("lb_certificates"), blobKeys)`.
- `web/client`: the Certificates page, TLS and HTTPS in the listener protocols with the certificate picker.
- Diagrams: none redrawn. `c2-containers.md` (the load balancer row) and `c4-code.md` (C4.2a) name the path.

**Trust boundaries, as they are now:** a tenant's private key crosses from the browser to the portal (TLS), rests in
PostgreSQL sealed, crosses to the Proxmox API in a POST body (`agent/file-write`) and from there over the guest
agent channel to the appliance, where it rests in clear in a root-only file. It therefore also rests in the
portal's own backup next to the key that opens it (`proxcloud-up.sh backup` writes the dump and `.env` side by
side) and in any Proxmox backup, snapshot, clone or replica of an appliance VM. The docs say so in three places
(Compose README, cloud integration, tenant guide).

**Why:** v0.11.1 is to be a complete layer 4 balancer: TCP, UDP and TLS. TLS on the balancer is what a tenant
expects from one, and what the Kubernetes controller needs next to serve a Service's TLS Secret.

**Why these choices:**

- *Files named by the chain's SHA-256, not by the certificate id.* A change of certificate is then a new file and
  a new config line: the existing check, swap and roll back of `haproxy.cfg` covers it, the file in use is still
  there when the new config is refused, and the config hash covers the certificate. An overwrite in place leaves a
  balancer that cannot reload or boot after a refused file.
- *The directory before any write.* qemu-ga creates a file with mode 0666 and ignores the umask (qemu `8f66cb79`
  `qga/commands-posix.c`:452-454, :469-490) and creates no directory (lab spike, 2026-11-22). The key is only ever
  written inside a directory already proven to be root's with mode 0700, under its temporary name too.
- *No update route.* With files named by content, a replacement is an upload and a listener change, which is one
  checked push; an in-place update would need its own converge of every balancer that names the certificate.
- *The cipher lists.* Octavia's default for a listener is TLS 1.2 and 1.3 with `CIPHERS_OWASP_SUITE_B`
  (`octavia/common/constants.py` at `9718c66`: three TLS 1.3 names, six ECDHE names, three DHE names). HAProxy
  takes the TLS 1.3 names in `ssl-default-bind-ciphersuites` and the others in `ssl-default-bind-ciphers` (HAProxy
  3.0 `doc/configuration.txt`, the two directives), and offers no DHE suite without DH parameters, so the three DHE
  names are left out instead of being dead text. `haproxy -c` warns for none of this, so the policy is tested by
  handshakes: TLS 1.1 and 1.0 refused, the six suites accepted each with a certificate of its kind, RSA key
  exchange, CBC and DHE refused (`TestLBApplianceTLS`, both appliance images).
- *SNI with a default, no `strict-sni`.* HAProxy presents the certificate whose CN or alternative names match the
  server name, and the first loaded one otherwise (HAProxy `doc/configuration.txt`, `crt`): the first certificate
  of a listener is its default, as on the load balancers tenants know.
- *Sealing.* `textcrypt.BlobKeys.Seal` (AES-256-GCM, a key derived per purpose from the configured encryption key,
  fails closed without one) with project and certificate id as additional data, so a blob moved to another row or
  project does not open.
- *Proxmox side.* `agent/file-write` takes 60 KiB of content, is `protected`, and runs inline with no worker task
  (qemu-server `58474c07` `src/PVE/API2/Qemu/Agent.pm`:612-680), so no task log holds a key. The access log of
  pveproxy and the node's journal are a drill check, not a test.

**Not in this change:** TLS from a Service's Secret (the controller's change), TLS to the members, client
certificates, a per-listener policy, OCSP stapling, a check of the certificate files' content in the applied-state
read (a file changed by hand is put right by the next push, and a push happens when the config's hash differs or
HAProxy does not serve).

**Files:** `internal/cloud/pve/lbtls.go`, `lbtls_test.go`, `lb.go`, `lbpair.go`, `lbl4_test.go`,
`lbcerttest/lbcerttest.go`, `testdata/haproxy-tls*.cfg`; `internal/platform/project/cloud_lb_certs.go`,
`cloud_lb_certs_test.go`, `cloud_lb_certs_integration_test.go`, `cloud_lb_pve.go`, `cloud_lb_pair_pve.go`,
`handler.go`, `teardown.go`; `cmd/api/main.go`; `test/integration/lb_tls_test.go`, `lb_certificates_test.go`;
`web/client/src/pages/network/CertificatesPage.tsx`, `LoadBalancersPage.tsx`; `docs/api.md`,
`docs/cloud-integration.md`, `docs/data-model.md`, `deploy/compose/README.md`, the tenant guide.

## 2026-11-22: UDP listeners on an appliance pair

**What changed:** no new container or relation: the load balancer appliance of a pair gains a second service, and
`internal/cloud/pve` a file. `lblvs.go`: `RenderLVS` (the config of a second keepalived that runs only health checks
and fills the kernel's IPVS table: one `virtual_server` per UDP listener and address, NAT, `alpha`, `UDP_CHECK` with
`PING_CHECK` or with a payload and a required reply, `TCP_CHECK`, `HTTP_GET`, `persistence_timeout`, `uthreshold`),
`lvsFiles` (the nftables table with the UDP masquerade on the tenant NIC, the forward chain with policy drop and the
two `notrack` chains for TCP; the `vs.*` and `send_redirects` sysctls; the script that loads the table before it
switches forwarding on and switches it off when the unit stops or fails; the unit `proxcloud-lvs.service`),
`LVSHash`, `Service.PushLVS` (write, `keepalived -t`, reload, and a proof that the IPVS table holds every virtual
server before a hash may be recorded), `RemoveLVS`, `LVSHealth` and `ParseLVSTable`. `lb.go`: `udp` leaves
`lbNotServed`; `LBHealthCheck` gains `payload` and `requireReply`, a UDP pool its own check list; `renderHAProxy` and
`ParseHAProxyStat` skip UDP pools; `HAProxyServing` takes the applied hash. `lbpair.go`: `ReadVRRPState` also answers
what the appliance's config files hash to and whether the UDP service serves (`VRRPState.HAProxySum`,
`KeepalivedSum`, `LVSSum`, `LVS`). `internal/platform/project`: `lbApplyPair` pushes the LVS files after HAProxy on
each appliance (standby first), records `lbAppliance.LVSHash`, removes the service with the last UDP listener and
pushes an appliance whose files are not the ones recorded; `lbAppliedHash`; `lbUDPNeedsPair` refuses UDP on a single
appliance; `lbPairHealth` merges the IPVS table's members. `web/client`: UDP in the listener protocols of a pair,
the UDP pool's options and the text on what its check does not see. Diagrams: none redrawn; the load balancer row of
`c2-containers.md` and the rows of `c4-code.md` name the UDP path.

**Why:** v0.11.1 is to be a complete layer 4 balancer, and HAProxy balances no generic UDP. LVS NAT with connection
tracking and a UDP masquerade on the tenant NIC is the one method that needs nothing on a member (its default route
is the tenant gateway, not the appliance) and is what Octavia's amphora does (`octavia/common/jinja/lvs/templates/macros.j2`:84-141
for `lb_kind NAT`, `persistence_timeout` and `uthreshold` per member, `lvs/jinja_cfg.py`:33-37 for `wrr`, `lc`, `sh`,
`amphorae/backends/utils/lvs-masquerade.sh`:36-46 for the UDP masquerade and the two `notrack` chains,
`amphora-netns.systemd.j2`:14-28 for `ip_forward`, `vs.conntrack`, `expire_nodest_conn`, `expire_quiescent_template`
and the sized connection table, `constants.py`:733-735 for a keepalived unit of its own, all at `9718c66`; it runs no
connection sync either). keepalived's keywords are those of keepalived.conf(5) at v2.3.3 (`instance`, `lvs_flush_on_stop`,
`alpha`, `lvs_sched`, `lvs_method`, `persistence_timeout`, `retry`, `delay_before_retry`, `delay_loop`, `uthreshold`,
`UDP_CHECK` with `payload` and `require_reply`, `PING_CHECK`) and `--check` of keepalived(8); `vs.snat_reroute` is
the kernel's `Documentation/networking/ipvs-sysctl.rst`. A second keepalived keeps VRRP out of every member change. The choices the lab spike of 2026-11-22 forced are in the code and in
`docs/cloud-integration.md` ("UDP listeners"): `alpha`, the ping beside the UDP check, chain names that are no nft
keywords, interface names read from the guest, the table before forwarding and `ip_forward` in no boot-time file,
and the comparison of the appliance's files with the recorded hashes. The service exists only on a pair with a UDP
listener, so no other balancer changes. Two rules came out of the review: the install line of the first UDP listener
names `nftables` alone and upgrades nothing (apt would upgrade, and so restart, HAProxy and keepalived on an appliance
in use), and an appliance that holds an LVS config its row records nothing of has the service taken off again, so
forwarding is never on without a record that some pass looks after.
## 2026-11-22: the managed platform builds a sandbox node group or cluster from its settings (dark)

**What changed:** no new container. Component "Platform installations" gains `internal/platformlife/sandbox.go` and
component "Platform runs" `internal/platformlife/sandbox_run.go`; one new relation, from the platform run to Proxmox
with the portal token for a pool and its access.
- Data model: `Spec.Sandbox` (`SandboxSpec`: placement `shared | separate | off`, the machines, `nodeRange` as one
  CIDR, `proxyAddress`, `domain`, `tls`, `system`), `Status.Sandbox` (`SandboxStatus`: what a run built, written before
  anything is built), `Secrets.Sandbox` (the separate cluster's token) and the sealed key of the proxy's certificate.
  `Component.Feature` in the BOM marks a component that only an installation whose settings ask for it renders.
- `Spec.platformCluster` is the one place the shared group joins the cluster: `renderInput`, `rollUnits`, `rollRoom`,
  `PlannedMemoryMiB` (through `machineGroups`, which also counts the separate cluster's machines), the machine and
  node counts of stage `cluster` and `machineDeployments` read through it. `BOM.For` is the one place a marked
  component is left out; the run renders from it (`acq.bom`) and keeps the whole BOM beside it (`acq.full`).
- Renders: `ClusterValues` gives the group its pool, range, resolvers, kubelet label and two taints
  (`sandboxGroupValues`); `componentPart` has `workload/sandbox` (no namespace placement) and keeps the proxmox-csi
  node plugin off the group; `SandboxApplication`, `SandboxClusterValues` and `SandboxCredentials` are the separate
  cluster on the seed's ArgoCD.
- Runs: `sandboxAccess` (stage `cluster`, before the cluster's Application) makes the pool `proxcloud-sbx` and writes
  one ACL row (`pve.SetSandboxPoolAccess`) or mints a token (`pve.MintClusterTokens`, with the platform network's
  vnet in its scope); `sandboxSettled` ends the stage; `sandboxCertificate` and `sandboxCluster` are in stage
  `workload-platform`; `removeSandboxCluster` and `removeSandboxAccess` are the Remove. `rolloutGate` lets the
  templates of a group no run has built through at step 0.
- Rules: `validateSandbox`, `sandboxSiteProblems`, `SandboxProblems` (refused while the BOM has no sandbox chart, and
  for `tls.mode: secret`),
  `KeepSandbox`, `sandboxFixed`, `sandboxChanges` (plan rows), `sandboxGrowth` (the capacity row fails for machines
  not built), `sandboxCheck` (Check row `sandbox`); `Classify` has class `added` for a marked chart of our own, and
  `move` refuses a machine-replacing upgrade while the separate cluster exists.

**Why:** v0.12.0 offers sandboxes on the managed platform in two placements. This is the lifecycle half; it stays
dark because no BOM names the sandbox chart. A pool of its own because the provider sync must write the VM firewall
of a sandbox machine with the portal token, which holds `NoAccess` on `proxcloud-system`. The group goes through the
render's own group list because a group added beside it would render at the new version at the first step of a roll
and be stopped by the gate. The separate cluster is a Kamaji cluster on the platform cluster and not a second
kubeadm cluster from the seed: one more control plane VM is what a small site lacks, and the roll, the stages and
Remove are written for one cluster. No run upgrades a tenant-style cluster, so it is rebuilt instead.

**Diagrams updated:** [c3-components.md](c3-components.md) (the two components' files and responsibilities). No
diagram edge changes: the run already talks to Proxmox with the portal token.

## 2026-11-22: a load balancer's listeners get a protocol, and the layer 4 options (#431)

**What changed:** no new component, container or relation; the data model of a `LOAD_BALANCER` row grew.
`internal/cloud/pve`: `LBListener` carries `protocol` (`tcp`, `udp`, `tls`, `http`, `https`), `certificates`
(reserved), `connectionLimit` and `timeoutClientData`; `LBPool` carries `sessionPersistence` (`LBPersistence`, type
`source_ip`), `proxyVersion` and the two member timeouts; `LBHealthCheck` the types `https`, `tls-hello` and `none`
and `interval`, `timeout`, `rise`, `fall`. `lbPoolProtocolOf` is the matrix from a listener's protocol to its pool's: Octavia's
`VALID_LISTENER_POOL_PROTOCOL_MAP` (`octavia/common/constants.py`:210-221 at `9718c66`: TCP in front of HTTP, HTTPS,
PROXY, PROXYV2 or TCP; HTTP in front of HTTP or PROXY; TERMINATED_HTTPS in front of HTTP or PROXY; UDP in front of
UDP) cut to one pool protocol per listener protocol, PROXY being a pool option here and not a pool protocol;
`lbFamily` the transport in a listener's key (validation and `LBListenerRules`), `lbNotServed` the one place that
refuses `udp`, `tls` and `https` until an appliance serves them, and `lbFrontendMode` what the renderer and
`ParseHAProxyStat` ask before they count on a HAProxy frontend. `renderHAProxy` writes the options
(`maxconn`, `timeout client`, `timeout connect`, `timeout server`, `timeout check`, `default-server inter fall rise`,
`stick-table` with `stick on src`, `send-proxy`, `check-ssl verify none`, `option ssl-hello-chk`, and for a pool
without a check no `check` and `load-server-state-from-file none`, so that a member saved as down is not kept down
with nothing to raise it).
`internal/platform/project`: `lbSpecOfRequest` reads the body of `UPDATE_CONFIG`. `web/client`: the load balancer
page edits all of it.

**Why:** v0.11.1 makes the balancer a complete layer 4 one (TCP, UDP, TLS ended on the balancer). This is the model
the UDP renderer, TLS termination and the Kubernetes gateway's annotations build on, with every option HAProxy
already serves live now. The protocol sits on the listener, each listener keeps its own frontend that ends in a
default backend, certificates are a list on the listener and persistence and health are typed, so that layer 7
rules later add fields and move none.

**Diagrams:** none (C4.2a gained the rows of `lbPoolProtocolOf`, `lbNotServed`, `lbFrontendMode` and
`lbSpecOfRequest`, and the row of `RenderHAProxyOn` names the options). No stored row and no config of an existing
balancer changes: the goldens of before are byte for byte the same.

## 2026-11-22: a load balancer loses no request at a reload or a node change (#430)

**What changed:** no new component, container or relation. `internal/cloud/pve`: the HAProxy config of every balancer
names a state file and reads it back (`haproxyGlobal`), sends a connection a member does not take to another member
(`option redispatch 1`, `retries 3`, connect timeout 2 s, was 5), and names a backend by its pool instead of its
place (`lbBackends`, used by the render and by `ParseHAProxyStat`); the apply saves `show servers state` before its
reload (`haproxyReload`); keepalived's track script also asks for the config's first listener (`lbPairFiles`,
`lbWorkerFn`); `LBHealth` tells a HAProxy that does not answer from a VM that does not (`ErrLBNoHAProxy`); the VM
inventory takes `paused` for a known status (`inventoryVMPage`). `internal/platform/project`: a balancer's lock is a
lease its holder extends (`lbLock`, `lbLease`; it was a three-minute lock at seven places), a cluster's pool is named
by its Service and node port (`lbClusterServiceSpec`), a Service is ready when the appliance that holds the address
serves the config (`lbClusterApply`), a config an appliance refused goes to no other appliance in that pass and a
paused appliance holds no address (`lbApplyPair`), the pair's message names a paused appliance and an address holder
that is behind (`lbPairStatus`), and a replace reads the remaining appliance before it builds (`lbReplaceStep`).
`cmd/lb-controller`: a Node is sent from its first turn Ready on, and a controller that starts takes every node it
finds for a member (`readNodes`, `controller.members`), and a
Service's address is written when the portal answers ready (`turn`, `hasIngress`), as cloud-provider-openstack
does (`pkg/openstack/loadbalancer.go`, `ensureOctaviaLoadBalancer`, v1.34.0: an error while the balancer's
provisioning status is not `ACTIVE`, the status after it).

**Why:** the known issues `v0.11.0` shipped with (drill N3 of v0.11.0-rc.2: N3-8, N3-9, N3-5, N3-6, N3-7, N3-3 and
the nits N3-1, N3-2, N3-4): requests lost for 2.2 to 10.3 s at a reload or a node change, a change live 190 to 209 s
after an API stop, a paused VM that left its project's inventory unproved, a Service's address written minutes before
it answered.

**Diagrams:** none (C4.2a's rows of `RenderHAProxy`, `PushHAProxy`, `lbApplyPair`, `LBClusterState` and
`controller.turn` say the new behaviour). Every balancer's config changes: each is pushed once after the upgrade
(CHANGELOG, Upgrade notes).
## 2026-11-22: the sandbox chart and the cluster chart's per-group pool, range and DNS

**What changed:** a new chart, `proxcloud-sandbox` 0.1.0 (`deploy/charts/proxcloud-sandbox`, tag `proxcloud-sandbox-v*`
in `helm.yml`), the sandbox runtime of the managed platform in mode `shared` (a node group of the platform cluster) or
`separate` (the platform-owned sandbox cluster). It carries what `deploy/sandbox-cluster` applies on the installer path
(node-setup, telemetry, the guardrail, agent-sandbox v1.0.9, sandbox-proxy) and two new trust boundaries for shared
mode: the portal's sandbox identity holds cluster-wide only namespaces, RoleBindings of ONE namespaced ClusterRole and
nodes read, and ValidatingAdmissionPolicies keep its namespaces to `sb-*` with `proxcloud.io/tenant=true`, its
RoleBindings to that role and itself, and the firewall identity's node writes to the sandbox group; a pod policy on
every tenant namespace (both modes) allows only RuntimeClass `gvisor` and no host access but the read-only runtime
directory. The RuntimeClass's `scheduling` (one toleration, `proxcloud.io/sandbox`) and a CiliumNodeConfig on the
sandbox nodes keep gVisor pods and the network guard's CNI chain there. Cluster chart 0.1.18: a node group's own
Proxmox pool, address range (`InClusterIPPool`, `net0` with `defaultIPv4: false`) and DNS servers, and
`addons.sandbox` (the sandbox chart in mode separate). Neither chart is published or pinned yet: nothing renders them.

**Why:** v0.12.0 plan, PR 1 (`run-1/v0120-sandbox-plan.md`, corrections C1, C5, C6, C11, C15 and spike changes 1, 3,
5, 6, 7): sandboxes on the managed platform, shared or separate, on the platform network with a range of their own.

**Diagrams:** C2 (the chart node and its table row; the cluster chart row).

## 2026-11-22: sandbox-netguard reads per-node Cilium config (#422)

**What changed:** no new component or container. `sandbox-netguard -install` (node-setup on every sandbox node) now
reads, besides `kube-system/cilium-config`, the `CiliumNodeConfig` list of `kube-system` and its own Node's labels,
with its own service account (`sandbox-system/sandbox-netguard`: `get nodes`, `get`/`list ciliumnodeconfigs`,
`deploy/sandbox-cluster/telemetry.yaml`). The network-guard gate (`internal/cloud/sandbox/netguard.go`) reads the same
list with the portal's sandbox identity through the existing `kube-system` Role. Both decide per node with the shared
`internal/ciliumcni` (the agent's merge: ConfigMap, then matching `CiliumNodeConfig`s by name).

**Why:** v0.12.0 sandbox plan, spike changes 2 and 3 (`run-1/v0120-sandbox-plan.md`): in shared mode only the sandbox
nodes of the platform cluster hand the CNI config to netguard, through a `CiliumNodeConfig`; the cluster-wide check
kept node-setup from ever becoming Ready there.

**Diagrams:** C3 (a read edge from sandbox-netguard to the sandbox cluster).

## 2026-11-22: the services sync keeps running when an appliance is down

**What changed:** no new component, container or relation. `internal/cloud/pve`: a load balancer's appliance is never
asked for its addresses (`vmInventory.addresses`, `Service.ServerAddresses`), so a pair's public address no longer
enters a SERVER row, and a VM that Proxmox reports stopped or paused counts as known to have no guest agent
(`ServerSyncProvider.List`). `internal/cloud/syncjob`: a project's unproved inventory holds back that project's own
sync and the two provider passes that delete on a list (the seed sweep, the sandbox pass's sweep); the other
projects, the load balancer pass, provider isolation, worker firewalls, start at boot and the sandbox fence run
(`detectProxmoxCapabilities`, `syncProxmoxService`, `reconcileSandboxWorkers`), and the load balancer pass calls an
appliance gone only when its VMID is free in the cluster (`lbVMUnseen`). `internal/platform/lock`:
`ShedLock.Hold`, a lock taken for a lease and extended while its holder works. `internal/platform/project`: the
cluster converge takes `lbc-<clusterId>` with it (one minute, was 20), a controller's PUT starts a pass only when
the state changed, the balancer is not settled or the last look is a minute old (`lbPassDue`), and a cluster's pair
never takes a third appliance (`lbClusterBuild`). `internal/cloud/lbgw`: a refused credential is logged with the
cluster it claimed and the reason, and audited for a known cluster's revoked credential or wrong secret
(`authenticate`, `auditDenied`).

**Why:** the drill of v0.11.0-rc.1 (findings N2-1, N2-3, N2-4, N1-3): a stopped master appliance whose SERVER row had
cached the pair's address made its project's inventory unproved at every sync, which left out the load balancer pass
that starts it, and the isolation rules, worker firewalls, start at boot and sandbox pass of every tenant of the
provider; an API restart during a converge kept a cluster's balancer from converging for 24.7 minutes; every PUT of
a controller cost about 16 Proxmox calls.

**Diagrams:** none (C4.0's table gains the rows of the sync job and of `vmInventory.addresses`; C4.2a's rows of
`lbgw.Handler` and `Handler.LBClusterState`).

## 2026-11-22: a load balancer's config is recorded only when the appliance serves it

**What changed:** no new component, container or relation. Inside `internal/cloud/pve` the appliance's apply
(`haproxyReload`, `lbKeepalivedApply`) now proves what it did before it answers: HAProxy is started when stopped and
reloaded through its master socket in every case, and every `bind` of the pushed file must be a listening socket of
HAProxy (`lbServingFn`); keepalived must run after its change; files the guest agent wrote get root and 0644 (scripts
0755). An appliance is ready when dpkg reports the packages installed, no package manager runs and the units exist
(`lbReadyScript`). `ReadVRRPState` and the new `HAProxyServing` report whether HAProxy listens on every bind of its
config, and `LBHealth` the listeners and members the running HAProxy does not hold. In `internal/platform/project`
the converge (`lbApplyLocked`, `lbApplyPair`) asks every appliance with a recorded hash what it runs and pushes again
where a service is stopped or runs another config than its file, and records the pair's own hash only when an appliance is up with
the config; `lbPairStatus` names the cause and its remedy; `lbTakeOut` and `lbPutIn` state the row's status again
during a replace.

**Why:** the drill of v0.11.0-rc.1 (findings N2-2, N2-5, N2-6, N2-7): a pair refused every connection for 458 s after
Replace appliances while its row read `ACTIVE`, because the first config push met the haproxy package's own first
start and its hash was recorded without HAProxy ever loading the file.

**Diagrams:** none (the C4.2a table's rows of `PushHAProxy`, `lbApplyPair` and `lbReplace`).

## 2026-11-21: new clusters are offered the product load balancer

**What changed:** no new component, container or relation. The platform BOM pins cluster chart 0.1.17 for tenant
clusters (`tenantCharts.kubernetes`, record only on an installed platform; `pc-platform` stays on 0.1.16), so a new
cluster gets the load balancer controller when every gate holds. The consoles read a cluster's load balancer: its
mode off the values (`kamaji.LBMode`: the tenant's cluster row and the operator's cluster list), and the controller's
minted and last-seen times with the cluster's balancer row through `project.Handler.lbClusterView`, for the tenant
(cluster action `GET_LOAD_BALANCER`) and the operator (`GET /admin/service/{id}/k8s-clusters/{clusterId}/load-balancer`,
`admin.LBViewer` wired to `ClusterLBView`). The tenant's cluster page, the load balancer pages (a cluster's balancer
read-only) and the operator's provider form (`config.cluster.loadBalancer`) and clusters card (mode, the Load balancer
dialog with Enable and rotate) show and use them.

**Why:** v0.11.0 plan, PR 4 (`run-1/v0110-lb-plan.md`, with C4: the cost of NGINX Gateway Fabric's public address per
Gateway is said where the tenant turns it on).

**Diagrams:** none (the C2 rows of the gateway and the cluster chart, the C3 "Managed K8s create on Proxmox" row and
the C4.2a table's text).

## 2026-11-21: the load balancer controller of managed clusters

**What changed:** a new process on the services cluster, one per tenant cluster that has it: the load balancer
controller (`cmd/lb-controller`), a second binary of the `proxcloud-api` image, deployed by cluster chart 0.1.17
(`templates/lb-controller.yaml`) next to the cluster's control plane, as the proxmox-csi controller is. It reads the
tenant API through the Kamaji admin kubeconfig and is the caller of the gateway's `PUT /lb/v1/state` (C2 row) with the
cluster's credential from a Secret the portal writes (`<id>-lb-gateway`); its egress NetworkPolicy allows DNS, the
control planes of its namespace and the gateway only. The portal mints the credential at a cluster's create when every
gate holds (default mode: MetalLB serves only `proxcloud.io/internal`) and through the operator's "Enable load balancer
controller" for an existing cluster (class-only, `internal/platform/admin` → `project.Handler.EnableClusterLB` →
`kamaji.Service.EnableLBController`). The controller's image is `PROXCLOUD_LB_CONTROLLER_IMAGE`, written at create,
enable and chart bump, never by the sync. No new container image; the BOM still pins chart 0.1.16, so it ships dark.

**Why:** v0.11.0 plan, PR 3 (`run-1/v0110-lb-plan.md`, corrections C4, C11, C12): a Service of type LoadBalancer in a
tenant cluster gets a public address of the product's balancer, with no portal credential in the tenant and no
portal call into a tenant API its allowlist may shut.

**Diagrams:** none (the C2 gateway row, the C3 "Managed K8s create on Proxmox" row and the C4.2a table's text).

## 2026-11-21: the gateway accepts a cluster's load balancer state

**What changed:** the gateway listener of the API (C2, the CSI gateway row) serves a second call, `PUT /lb/v1/state`
(`internal/cloud/lbgw`), for a tenant cluster's load balancer controller with a per-cluster credential
`lb@proxcloud!<clusterId>` (collection `lbGatewayCredential`, SHA-256 only). The portal stores the state
(`lbGatewayState`) and converges the cluster's balancer, a pair of the container "Load balancers", in the background
(`cloud_lb_cluster_pve.go`): one address per Service, listeners bound to it, members only from the cluster's worker
addresses. The cluster's release (`kamaji.OnClusterGone`) revokes the credential first and deletes the pair. Docker
Compose can run the listener (`--cluster-gateway`), published on one host address, with a certificate the API makes
itself. No new container: the caller, the controller next to each cluster's control plane, comes with a later change.

**Why:** v0.11.0 plan, PR 2 (`run-1/v0110-lb-plan.md`, corrections C3, C5, C6, C11, C12, C14): the portal side of
cluster load balancers, so that a Service of type LoadBalancer can get a public address of the product's balancer.

**Diagrams:** none (the C2 rows' text only).

## 2026-11-21: a load balancer on an appliance pair

**What changed:** container "Load balancers" (C2) runs a new balancer on two appliance VMs instead of one, with
keepalived (VRRPv3, unicast over the project network, both `BACKUP`, `nopreempt`) moving its public address between
them; a balancer made before, or with `ha: false`, keeps the single appliance and its path unchanged. C4.2a gains the
pair's create, apply, status, replace and delete (`cloud_lb_pair_pve.go`), the keepalived render and push
(`pve/lbpair.go`), the listener-rule writer that keeps to its own rules and Proxmox's field limits (`SetLBRules`), the
ip filter set changed entry by entry (`SetIPFilterEntries`), and two metering corrections: the VM inventory's orphan
sweep skips addresses owned by a balancer (`lb:<id>`), and a pair's traffic is one counter per (appliance, balancer).
No new container, relation, billing type or quota key: the appliances bill as servers and volumes, the address as a
floating IP.

**Why:** v0.11.0 plan, PR 1 (`run-1/v0110-lb-plan.md`, with the independent check's C1 to C14 and the spike's S1 to
S5): a load balancer whose VM dies took its address down until the node came back. The spike measured 3.1 to 3.5 s
lost for a dead master and under 1 s for a planned switch.

**Diagrams:** none (the C2 row's text only).

## 2026-11-21: the BOM pins cert-manager v1.21.3

**What changed:** no component, container or relation. The platform BOM pins cert-manager v1.21.3 from the chart
mirror on the seed and on the platform cluster, with `upgradeFrom: ["v1.20.2"]`, and the installer's
`cert_manager_chart` follows (stage 40 on the management cluster, stage 50 on the services cluster). Component
"Platform installations" is unchanged: `Classify` now plans the move from the BOMs on Kubernetes 1.36.6 and refuses
it from those on 1.35.10 by the pair gate of the entry below. `images.clusterctl` is unchanged; its unused
`cert-manager` entry trails the pin until the next rebuild.

**Why:** v1.21.3 lists Kubernetes 1.33 to 1.36, where v1.20.2 lists up to 1.35, and 1.20 reaches end of life with
1.22.

**Diagrams:** none.

## 2026-11-21: an upgrade may move cert-manager

**What changed:** no component, container or relation. Component "Platform installations": `Classify` lets the
cert-manager entries of the BOM (component and chart name `cert-manager`, `thirdPartyMove`) move by their chart
version under the rules of the product's own charts (a version that lists the installed one in `upgradeFrom`, the
same version with another digest refused), as class `chart` in their wave; a BOM pair that also has a `seed` or
`machines` row turns each such row into a refused one. Every other third-party chart stays refused, with or without
`upgradeFrom`. The preflight gets the row `certificates` (`CertificatesCheck`): the Deployments `cert-manager`,
`cert-manager-cainjector` and `cert-manager-webhook` and every `certificates.cert-manager.io` on the seed and the
platform cluster, a warning or ok, never a failure. No run stage changes: the wave's gate (Synced, Healthy, the sync
with the chart's `startupapicheck` hook Succeeded) is the gate of the move.

**Why:** cert-manager v1.20 reaches end of life with 1.22, and 1.21 is the newest minor that supports both the
platform's Kubernetes 1.36 and the installer's 1.35. Its move restarts nothing tenants use; the other third-party
charts restart the CNI, the load balancer speaker, the database operator or the tenant datastores, and stay out. The
pin itself comes in its own change, after the chart mirror serves v1.21.3.

**Diagrams:** none.

## 2026-11-21: the wait for the tenants reads Deployments and pods; a token's ACL rows go with it

**What changed:** no component, container or relation. Component "Platform runs": `tenantsDown`, the read behind
`tenantGate` (between two units of a roll in stage 7, after every wave of stage 9), also reads on the platform
cluster every Deployment (`apps/v1`, through `ListCRsAllNamespaces`), the CloudNativePG `Cluster` objects and the
pods labelled `cnpg.io/cluster`: per TenantControlPlane the Deployment of the same namespace and name, per database
its Ready instance pods against `spec.instances`, and the Deployments in the namespaces of the BOM's components
`kamaji` and `cnpg`. `downBefore` compares with `status.tenantsDownBefore`. A Node the run deleted stays an item of
its stage (`deletedNodes`) and is reported through the new hook `Runner.OnNodeDeleted`, which `cmd/api` turns into
an audit entry. Component "Proxmox client": `DeleteAPIToken` lists the ACL and removes the rows of exactly that
token (`PUT /access/acl`, `delete=1`) before it deletes the token. Component "Managed databases": the sync provider
reads the project namespace's pods for a database that is not ready and puts the scheduler's reason for a pod it
cannot place into the cached row (`database.status_message`); the tenant console shows it.

**Why:** the second lab drill of `v0.10.1` (candidate rc.2). The wait between two units read only what ArgoCD and
the Kamaji operator write; the drain of the `kamaji` machine evicted the operator together with the tenant's
control plane, both kept saying Healthy and Ready, and the next unit began while the only tenant API server was
away. The run's stored record lost the item of the Node it had deleted, a released cluster token left dead `acl:`
lines in `user.cfg`, and a database without room on its nodes read PROGRESSING without a reason.

**Diagrams:** none.

## 2026-11-20: the platform BOM pins cluster chart 0.1.16

**What changed:** no component, container or relation. The platform BOM (release `0.10.1-rc.2`) pins Helm chart
`proxmox-kamaji-cluster` 0.1.16 for the platform cluster and for new tenant clusters, with `upgradeFrom` 0.1.13,
0.1.14 and 0.1.15; `c2-containers.md` says which cluster chart version is published and pinned.

**Why:** the chart with the node deletion timeout is published from its tag, and the second candidate of `v0.10.1`
needs it in its BOM so that a platform whose machines are being replaced gets it with a Retry.

**Diagrams:** none.

## 2026-11-20: a Node no Machine owns, an upgrade carried under a later BOM, codes with digits

**What changed:** no component or container. Component "Platform runs": the wait for the platform cluster's nodes
(`acq.nodes`, used between two units of a roll and in stage 9) deletes a Node that is not Ready and that no Machine
owns (`orphanNodes`; `kamajik8s.Client.DeleteNode` with a uid precondition, through the platform cluster's API), and
`NodesCheck` gives the preflight a row `nodes` (the admin handler opens the two clusters with `RollClients`).
`move` lets this build's BOM take the place of the unfinished target while a roll still has a unit to replace, when
the two differ only in the product's own charts and the release (`carries`; `Upgrade.Carried`). `rolloutGate` lets
ArgoCD compare a render that carries the cluster chart's `nodeDeletionTimeoutSeconds` as the live Application has it
(`gateRender`). Stage `seed-k3s` records the etcd snapshot's path (`status.seed.preUpgradeSnapshot`), stage `images`
reads a job's tries (`Imports.JobTries`). Component "Durable jobs": `ValidCode` is the exported rule of a
classification code and allows digits. Helm chart `proxmox-kamaji-cluster` 0.1.16 renders
`deletion.nodeDeletionTimeoutSeconds` on the control plane and on every MachineDeployment. "Template updates": a
`template_missing` row names no VMID another guest holds.

**Why:** the lab drill of `v0.10.1-rc.1`: with one control plane machine Cluster API left the old machine's Node
behind (its 10 seconds for the delete end inside the hand-over of the API address) and the run waited for a node
count that could not come true; the seed stage's codes carry a digit the job store refused; a site that stands in
the middle of a roll needs the corrected chart without starting over.

**Diagrams:** none.

## 2026-11-20: one CIDR rule for values that end in a Kubernetes field; quiet audit rows; the server row's identity

**What changed:** no component or container. A shared rule, `cloud.StrictCIDRs` (`internal/cloud/cidr.go`), is used
by the inputs whose CIDRs become `loadBalancerSourceRanges` on the platform cluster: "Managed databases"
(`DatabaseSpec.Validate`, `SET_ALLOWED_CIDRS`), "Managed Kubernetes" (`ClusterSpec.Validate`), "External services"
(`KamajiAllowedCIDRsErr` on a provider save, a note in `KamajiConfigNotes`, the default read without host bits for a
new cluster) and "Platform installations" (`Installation.ArgoSourceProblems` at the save, a warning in the Check row
`argocd-access`). Each takes what is stored as it is and refuses a new entry that is not canonical. The admin audit
middleware writes no event for a handler that called `audit.NoEvent`; the template Withdraw and Delete handlers call
it for a repeat that wrote nothing (`LifecycleResult.NoOp`). The refresh of a SERVER row after an action keeps the
keys only the sync reads (`pve.KeepRowIdentity`).

**Why:** Kubernetes 1.36, the version of the v0.10.1 BOM, refuses a new CIDR with host bits in a built-in field and
keeps a stored one; the product accepted them. The two other changes are findings of the v0.10.0 lab round and of the
first site on v0.10.0.

**Diagrams:** none.

## 2026-11-20: the seed's k3s without leader election, and the way back across a minor

**What changed:** no component or container. Component "Platform runs": `SeedUserData` writes one more file at a
seed's first boot, the k3s config drop-in `/etc/rancher/k3s/config.yaml.d/10-proxcloud-leader-elect.yaml`
(`leader-elect=false` for kube-controller-manager, kube-scheduler and k3s's cloud-controller-manager), and the Job of
stage `seed-k3s` (`SeedK3sJob`) writes the same file after the checksum and before it replaces the binary. Component
"Platform installations": the classifier lists it as one more `site` row, `seed-k3s-config`, and the row
`seed-k3s-binary` and the message of `seed_k3s_timeout` give the way back by hand (`seedK3sWayBack`): the previous
binary within a minor, and k3s's rollback with the etcd snapshot the Job saved across one.

**Why:** a seed is one k3s server, and a lease missed under disk load ended k3s on a lab seed; v0.10.1 is the first
move of the seed across a k3s minor, where the previous binary alone is no way back.

**Diagrams:** none.

## 2026-11-20: the platform BOM names k3s v1.36.6+k3s1 and Kubernetes 1.36.6

**What changed:** no component or container, and no code of one. The BOM's `seed.k3s`, `kubernetes.version` and
`kubernetes.nodeImage` move one minor up, so "Platform runs" takes, for the first time on a released BOM, the paths
it has had since v0.10.0: stage 5a (the seed's k3s) and the roll of the platform cluster's machines in stage 7. The
installer's `pc_versions.k3s` and `pc_defaults.services.k8s_version` stay at 1.35.10; the test that tied them to the
BOM lets them be one minor behind. The pair check `TestUpgradeRollsNoMachine` compares a pair that replaces machines
at step 0 of the roll.

**Why:** v0.10.1 moves installed platforms to Kubernetes 1.36. The installer path is left out: its `make upgrade`
has none of the run's gates and was not studied for 1.36.

**Diagrams:** none.

## 2026-11-20: the seed-backup row reads with two tokens and says what it cannot see

**What changed:** no component or container. Component "Platform installations": `SeedBackupCheck` takes the portal
client and the CAPI token's client (`capmox@pve!capi`, when stored) and reads `GET /access/permissions` next to each
store listing: a store counts as read only where a token holds `Datastore.Allocate` on it, or
`Datastore.AllocateSpace` with `VM.Backup` on the seed VM. For the other backup stores the row says that the portal
cannot see the seed's backups; it warns only while a move that replaces the seed's k3s waits to be started (the
preflight asks `PlanFor`; the plan and `POST …/runs` always). `SeedBackupMissing` names what the operator checks.
New test package `internal/cloud/pve/pvetest`: a fake Proxmox that leaves backups out of a listing as Proxmox does.
Component "Template updates": `Withdraw` takes the `TemplateUsers` reader Delete already used, for its warning.

**Why:** Proxmox answers a backup listing with `200` and without the archives the token may not read, and the portal
token is fenced off the seed VM, so the row reported "none" on every site (lab round of v0.10.0-rc.1). No Proxmox
privilege is added and no ACL changes.

**Diagrams:** none: the portal already calls Proxmox with both tokens.

## 2026-11-20: the platform cluster's ArgoCD can be given an address (opt-in)

**What changed:** no component or container. Component "Platform installations": `Spec.Access.ArgoCD`
(`{address, sources[]}`, not a fixed field), `Status.ArgoCDURL` and `Status.ArgoCDSources`, the plan row
`access.argocd` (`argoAccessChange`) and the Check row `argocd-access` (`argoAccessCheck`). Component "Platform
runs": `componentPart` renders the block into the values of the Application `pc-platform-argocd` (Service type
`LoadBalancer`, the MetalLB address annotation, `loadBalancerSourceRanges`, `server.insecure` left out); stage
`workload-platform` reads the Service `argocd/argocd-server` on the platform cluster after the component's wave
(`argoAddress`), records the URL, and waits then fails with `argocd_address_unavailable` when MetalLB gave no
address. New relation, present only when the operator sets the block: an operator's browser reaches the platform
cluster's ArgoCD over HTTPS at a MetalLB address, from the named networks. The seed's ArgoCD gets none.

**Why:** the only way into that ArgoCD was a port-forward with a one-hour kubeconfig. The seed's is left out
because its admin controls Cluster API and every machine. No credential is stored or returned: the sign-in stays
ArgoCD's own `admin`, read through the existing break-glass route.

**Diagrams:** `c3-components.md`: rows "Platform installations" and "Platform runs". No box or arrow changed in
`c1-context.md` or `c2-containers.md`: the relation is optional and off by default.

**Not verified:** on a lab; whether the platform cluster enforces the source ranges is the open point.

## 2026-11-20: an upgrade run replaces the platform cluster's machines, one unit at a time

**What changed:** component "Platform runs": new file `internal/platformlife/roll.go`. Stage `cluster` of an upgrade
run whose BOM pair has a `machines` entry takes `(*acq).roll` instead of the single apply: per step it records the
step on the installation (`status.clusters[0].roll`, only ever raised), runs `rolloutGate` with the step (only the
step's own unit may be out of sync), applies the Application `pc-platform` rendered at that step, waits for ArgoCD's
sync of that source, then for the unit's owner and Machines (read on the seed), the nodes and the tenants (read on
the platform cluster). The order is in the rendered values (`RenderCluster.Roll`, chart keys `kubernetesVersions` and
`deleteFirstOn` of `proxmox-kamaji-cluster` 0.1.15), never a patch of a live object. A run may carry `part: "seed"`
(`stageIDs(kind, part)`): the stages up to `seed-platform` only. Stage `validate` ends with the roll's pre-checks
(`ReadRoll`). Stage `seed-vm` writes the seed VM's firewall options only when they differ. Component "Platform
installations": `Classify` has class `machines` for `kubernetes.version` (never back, at most one minor up),
`kubernetes.nodeImage` and, with a new node image, `images.kubeVip`; an upgrade plan has `parts` (seed, platform)
with a phrase each and the rows `roll`, `roll/<unit>`, `roll-vm/<unit>`; `capacity.go` shares one memory read between
the Check row and the roll (`readMemory`, `rollRoom`: one spare at a time, surge or delete-first per unit). The
`seed-backup` row counts an archive only when it is of this seed VM. Relation added: the admin handler reads the
platform cluster's API (PodDisruptionBudgets, CloudNativePG clusters) and the seed's Machines and Applications for
`GET …/plan` and `POST …/runs` of such an upgrade (`rollRead`), as the runner already did in its stages.

**Why:** a BOM that names another Kubernetes version or node image was refused, so an installed platform could never
follow one. The step is stored and not read from the cluster because a misread must never render a replaced unit
back to the old version. Two parts because the image must be on every node, proven by a read of Proxmox, before the
operator confirms the replacement.

**Diagrams:** `c3-components.md`: rows "Platform installations" and "Platform runs". No box or arrow changed in
`c1-context.md` or `c2-containers.md`.

**Not verified:** on a lab. No BOM on main names another Kubernetes version, so no upgrade between released BOMs
takes this path.

## 2026-11-20: the platform BOM pins cluster chart 0.1.15 and database chart 0.5.2

**What changed:** no component, container or relation. `deploy/platform/platform-bom.yaml` names
`proxmox-kamaji-cluster` 0.1.15 (`sha256:c4ab5bcb...`) for `pc-platform` and `tenantCharts.kubernetes`, and
`database-cluster` 0.5.2 (`sha256:8cd4be2e...`) for `tenantCharts.database`, both with the digest ghcr.io serves.
`pc-platform` has `upgradeFrom` 0.1.13 and 0.1.14, so the classifier ("Platform installations") allows the move from
every previous BOM, 0.8.0 to 0.9.1.

**Why:** both charts were published from their tags; the per-node Kubernetes version and delete-first rollout of a
node group, and a database of one instance without a disruption budget, reach a platform only through the BOM.
0.1.13 stays in `upgradeFrom` because a build takes only its own BOM as a target: a 0.8.x platform would otherwise
have no move to this BOM.

**Diagrams:** none changed. `c2-containers.md`: the row of chart `proxmox-kamaji-cluster` says which version is
published and pinned.

**Not verified:** on a lab.

## 2026-11-20: an upgrade run replaces the seed's k3s in place (stage seed-k3s)

**What changed:** component "Platform runs": an apply has one more stage, `seed-k3s`, between `seed-identity` and
`seed-platform` (`internal/platformlife/seedk3s.go`). On every run it reads the seed's node and records its k3s
version; on an upgrade run whose BOM names a newer k3s it creates one privileged Job on the seed that saves an etcd
snapshot, downloads the BOM's k3s binary, checks its sha256, swaps the binary and restarts k3s, then waits until the
node reports the new version and deletes the Job. The download and checksum lines are shared with the seed's first
boot (`k3sFetch`, used by `SeedUserData` and `SeedK3sJob`). Component "Platform installations": the classifier
(`Classify`) allows a `seed.k3s` change that is a patch, a k3s build or one minor up (class `seed`, plus three
`site` rows for what the stage writes on the seed) and refuses the rest; the preflight has a row `seed-backup`
(`SeedBackupCheck`: `vzdump` archives of the seed VM on the stores of its node, read with the portal token); the plan
and `StartRun` refuse such an upgrade with `seed_backup_missing` unless the row is ok or the request carries
`seedBackupTaken`. The Proxmox read is in the route (`admin/platform.go`), not in the store's transaction. Charts:
`proxmox-kamaji-cluster` 0.1.15 reads `nodeGroups[].kubernetesVersions` and `deleteFirstOn` (MachineDeployment
only), `database-cluster` 0.5.2 sets `enablePDB: false` on a CloudNativePG Cluster of one instance; neither is
tagged or pinned by the BOM.

**Why:** a platform could not follow a release whose BOM names a newer k3s: the pin was refused, and the seed is never
rebuilt. The portal has no shell on the seed, only its API, so the change is made by a Job there; it reuses the
clusterctl image the BOM already pins and the seed already holds, so no new image, download source or BOM field is
needed. The backup is asked for because the seed holds the Cluster API state of every platform machine and nothing in
the product restores it. The two chart changes are what the machine roll of the next change needs; they ship first
because a chart is tagged and pinned only after its change is merged.

**Diagrams:** none changed: no container, relation or boundary moved. `c3-components.md`: the Platform runs row names
the stage and its file.

## 2026-11-19: templates and VMs get a graphical display; the serial port stays

**What changed:** components "Template updates" and "PVE client": a new template is made with `vga: std` instead of
`vga: serial0` (`Executor.importDisk`, `pve.ImportImage`; also `images/build.py` and `images/vm_export/coldboot.py`);
`serial0: socket` stays. Component "Sync job": `templateupdates.StartNodeTemplatesAtBoot` is now
`templateupdates.SyncImportedTemplates` and also writes `vga: std` on a held, not withdrawn template of either
variant whose display is a serial port; `syncProxmoxService` calls the new `pve.Service.ShowGraphicalDisplay`, which
does the same on the **stopped** VMs and the templates in the project's pool (not a locked VM, not a Kubernetes
worker, never a running VM). Component "PVE client": `Client.StartVM`, the one start of the portal, first calls
`Client.ShowGraphicalIfStopped`: status read, write only on a stopped VM without a lock, and a `revert` if the values
in effect still show the serial port afterwards. Component "Project API": `GET_CONSOLE_STATE` reads `vga` from the
values in effect (`GetVMConfigCurrent`). Component "Platform runs": unchanged, stage 7 does not write `vga`.

**Why:** the Proxmox web UI opened every VM of the product on the serial terminal, an empty page until a key is
pressed. The owner wants the usual graphical console by default, with the serial terminal still selectable. Clones
copy the display from their template, so the templates and the VMs that exist need the write too. Proxmox cannot
apply `vga` to a running VM and keeps it as a pending change, and the strict readers (`inventoryCurrentConfig`,
`holderCurrentConfig`) refuse a VM with any pending change: a write on running VMs would have stopped the project
sync and the volume and server operations. So the write is made only where it lands at once, and a running server
gets it on the portal's own start. Workers and platform machines are started by CAPMOX, not by the portal: they
change when they are replaced by clones of a new template.

**Diagrams:** none changed. `c3-components.md`: the Sync job row names the two passes.

## 2026-11-19: Template updates can delete a withdrawn template

**What changed:** component "Template updates": `templateupdates.Service.Delete` behind
`DELETE /admin/template-updates/templates/{id}` destroys a withdrawn template of the portal's own import and frees
its receipt through `MarkTemplateGone`. It reads, besides Proxmox, the Kubernetes providers' version maps and the
cached node groups of their clusters (`admin.Handler.templateUsers`), and the managed-services installations.
Component "PVE client": `DeleteVMConfigDisks` (a destroy with `purge=1` and without
`destroy-unreferenced-disks`), and `StorageContent.Parent`. No container, relation or boundary changed, and no
Proxmox permission: the destroy takes `VM.Allocate`, which `ProxCloudPlatform` holds on `/pool`.

**Why:** withdrawn templates could only be removed with `qm destroy` on the node (owner request for v0.10.0; the
production site holds four).

**Diagrams:** none changed.

## 2026-11-19: the sync leaves withdrawn node templates alone; a cluster release deletes a CSI token only when one exists

**What changed:** component "Sync job": `templateupdates.StartNodeTemplatesAtBoot` skips a node template tagged
`pc-tu-withdrawn`, without reading its config. Component "PVE client": `RevokeClusterCSIToken` (the cluster
release through `RevokeClusterTokens`, and the CSI migration) reads `GET /access/users/csi@pve/token` and sends
the `DELETE` of `csi@pve!<cluster id>` only when the list names it; when the list cannot be read the delete is
sent as before. No container, component, relation or boundary changed, and no Proxmox permission: the list takes
what the delete takes.

**Why:** the pass wrote `onboot` on withdrawn imports, which are kept for forensics and which the operator of the
production site had been told would not be touched; that write stopped the site's sync. And every delete of a
tenant cluster left a `500` in the Proxmox log for a token that was never minted (audit of lab round 3 of v0.9.0,
A-1).

**Diagrams:** none changed. `c3-components.md`: the Sync job row says which templates.
## 2026-11-19: PostgreSQL image pinned to a minor release in the Compose install and the app chart

**What changed:** no component, container or relation. Container "PostgreSQL": the Compose install names
`postgres:17.12-alpine` (before `17-alpine`) and the app chart's CloudNativePG cluster
`ghcr.io/cloudnative-pg/postgresql:18.6` (before `18`). Admin console, "Platform installations": the refusal
`bom_installed` is shown as a plain message.

**Why:** `proxcloud-up.sh upgrade` pulls every image of `compose.yaml`, so the moving tag restarted PostgreSQL and
Keycloak during a portal upgrade on a production site (upgrade to 0.9.0).
## 2026-11-19: the plan names the API firewall rule, the boot-store row marks leftover volumes, the tenant path test ends with a Remove

**What changed:** no component, container or relation. "Platform installations": `GET …/plan` of an installed
platform reads the cluster firewall with the portal token and lists the entry `pve-api-rule` (class `site`, stage
`seed-vm`) in the apply's and the upgrade's changes while Proxmox does not hold the rule (`Plan.ListAPIAccess` in
`internal/platformlife/apiaccess.go`); the Check row `boot-store` says "VM ids" and asks `/cluster/nextid` for each
id it names, to mark one that no guest holds as a leftover volume. "Platform runs": the `platformTenantProbe`
document is deleted when a Remove wipes the recorded status (`Store.Mutate`) and when an install starts
(`Store.StartRun`). No new Proxmox permission: the portal token already reads the cluster firewall rules, and any
token may call `/cluster/nextid`.

**Why:** the production upgrade to v0.9.0 wrote a firewall rule its plan had not named (a platform installed by
0.8.x never had the rule), and lab round 3 of v0.9.0 found the row naming a VM that does not exist (R3-1) and a
freshly installed platform answering the removed one's tenant path verdict (R3-2).

**Diagrams:** none changed.

## 2026-11-19: the provider sync sets onboot on node templates and tenant workers

**What changed:** component "Sync job": each cycle, per Proxmox provider, `Job.startAtBoot` sets `onboot` where it
is missing on the Kubernetes node templates that a Template updates receipt of this portal holds
(`templateupdates.StartNodeTemplatesAtBoot`, wired in `cmd/api/main.go` by `WithNodeTemplates`) and on the running
worker VMs of the tenant clusters this portal has (`pve.StartWorkersAtBoot`: a VM in a project's pool with the tag
`pc-k8s-<cluster>` of a cluster row of that project). No container, component, relation or boundary changed, and
no Proxmox permission: the portal's token already holds `VM.Config.Options` on `pc-templates` and the tenant pools.

**Why:** `onboot` was written on a node template only at its import, so a site upgraded from 0.8.x kept templates
and workers without it, and its tenant workers stayed stopped after a node reboot (lab round 2 of v0.9.0-rc.1,
finding G2F-1).

**Diagrams:** none changed. `c3-components.md`: the Sync job row names `startAtBoot`.
## 2026-11-19: texts of the upgrade plan, the wave message, `bom_installed`, the join log filter

**What changed:** no component, container or relation. "Platform installations": the plan's impact texts say that
ArgoCD syncs, and runs a hook, only where the new chart renders an object differently; a stage's progress reads
`step N of M, wave W` with the BOM's wave number; an apply that names the installed BOM as `targetBom` is refused
with `409 bom_installed`. The join log readout of a worker (`internal/platform/admin/kamajimachines.go`) drops the
SSH host key output and cloud-init's tables also behind the time stamp every line of a real log begins with.

**Why:** findings R2-1, R2-2, R2-3 and G2F-4 of the second lab round of 0.9.0-rc.1: three of four chart moves were
not synced and no hook ran, the plan and the run numbered waves differently, the wrong target was answered as a
wrong confirmation, and the key art filter never matched.

**Diagrams:** none changed.
## 2026-11-19: a larger control plane is a change of the plan, and blocks where it does not fit

**What changed:** no component, container or relation. C3, "Platform installations": the plan of an installed
platform (`plan.go`) lists a control plane count above the one a run built (`status.clusters[].controlPlaneReplicas`)
as a change; the `capacity` row (`capacity.go`) fails on an installed platform for that growth when its node has no
room, and still warns for what a run placed; `GET …/plan` reads the nodes with the CAPI token when the plan has such
a change and puts the failed row in `blocking`.

**Why:** lab round 2 of v0.9.0-rc.1, finding G2F-2: 3 saved over 1 on a node without room was accepted, the Check
stayed ok with a warning and the plan showed no change and nothing blocking, so the apply would have met a machine
CAPMOX refuses for good. The plan compared BOMs only, and the row made every finding a warning once installed.

**Diagrams:** none changed. `c3-components.md`: the row "Platform installations".

**Not verified:** on a lab.

## 2026-11-19: the platform BOM pins cluster chart 0.1.14 and platform chart 0.1.3

**What changed:** no component, container or relation. `deploy/platform/platform-bom.yaml` names
`proxmox-kamaji-cluster` 0.1.14 (`sha256:71455927...`) for `pc-platform` and `tenantCharts.kubernetes`, and
`proxcloud-platform` 0.1.3 (`sha256:e6873498...`) for `capi`, `capi-tenant` and `platform`, both with the digest
ghcr.io serves. Each of the four components has `upgradeFrom` with the version it replaces, so the classifier
("Platform installations") allows the move from the BOMs of 0.8.0, 0.8.1 and 0.8.2.

**Why:** both charts were published from their tags; the control plane count, the VLAN tag, the node groups'
MachineHealthCheck and the `delete` on Machines reach a platform only through the BOM.

**Diagrams:** none changed. `c2-containers.md`: the rows of charts `proxmox-kamaji-cluster` and
`proxcloud-platform` say which version is published and pinned.

**Not verified:** on a lab.

## 2026-11-19: project invitations can be listed and revoked

**What changed:** C3, component "Project invites": responsibility extended. The inviter and a project admin list
and revoke pending invitations (`GET /project-invites/project/{projectId}`,
`DELETE /project-invites/project/{projectId}/{inviteId}`); the answer carries the link, and says whether a mail
was handed to a gateway. No new component, container or relation.

**Why:** in the production acceptance of v0.8.0 an invitation answered 202 and nothing else was visible, and a
site without SMTP sent no mail (#339).

**Diagrams:** none changed. `c3-components.md`: the row "Project invites".

**Not verified:** on a lab.

## 2026-11-19: presets and the platform cluster's control plane count

**What changed:** `c3-components.md`, "Platform installations": the spec's control plane is 1 or 3 machines on one
node; a create or update may name a preset (`preset.go`), which is expanded and not stored; the preflight gains
the `capacity` row (`capacity.go`); the status of a cluster records the control plane count a run built, which the
update's shrink rule reads. "Platform BOM and renderers": `ClusterValues` writes the control plane's replica count
only above one and only for a cluster chart that reads it. `proxmox-kamaji-cluster` 0.1.14 reads
`controlPlane.kubeadm.replicas` and `controlPlane.kubeadm.vipLease`. No new component, container or relation.

**Why:** on the first production install the operator sized every machine by hand and compared totals with
Proxmox by hand; design P1 asks for presets and a control plane count of the platform cluster (#341).

**Diagrams:** none changed. `c3-components.md`: the rows "Platform installations" and "Platform BOM and
renderers".

**Not verified:** on a lab. Chart 0.1.14 is not published, and until the BOM pins it three machines are refused.

## 2026-11-19: the register stage offers a Kubernetes version and applies the attach choice

**What changed:** C3e, "Platform runs" (`c3-components.md`): the register stage also offers the BOM's Kubernetes
version when its node image is published and the provider does not name that version, once per version
(`status.kubernetesOffered`; `internal/platformlife/tenants.go`; route `POST …/kubernetes-version` in
`internal/platform/admin/platformtenants.go`), and applies a changed `spec.tenants.attach` once through
`PlatformAttach` (attach policy, and for `all` a `providerattach` run, audited). No new component and no new edge:
`platformlife` already called the admin handler (`PlatformRegister`), and the admin handler already used
`providerattach` and Template updates' reads.

**Why:** after a green install every tenant cluster create was refused: the Kubernetes provider was registered
with no version and neither provider was attached to a project (design decision 51, #342).

**Diagrams:** none changed. `c3-components.md`: the row "Platform runs".

**Not verified:** on a lab.

## 2026-11-19: the installation writes site prerequisites; the Proxmox API firewall rule

**What changed:** "Platform installations" gains a responsibility: a save of an installation writes into its
provider's `config.network` (`internal/platform/admin/platform_site.go`): the installation's addresses into
`blockedCidrs` (recorded in `platformBlockedCidrs`, so that a later save takes off the ones no longer needed and
no other), and `"dhcp": false` on a default simple tenant zone that Proxmox does not have. The platform tokens
also arrive as one pasted line of the root command (`pve.EnrollScript`, `platformlife.ParseEnrollLine`,
`Store.SaveEnrollment`). The preflight has rows `boot-store` and `pve-api-rule`. "Platform runs" gains one write
with the portal token: the cluster firewall rule for the Proxmox API (`internal/platformlife/apiaccess.go`,
`(*pve.Service).EnsureAPIAccess`), written in stage 3 and at every apply, deleted by Remove.

**Why:** the hand steps of the first production install (design P3, decisions 14 to 17, #340).

**Diagrams:** none changed. `c3-components.md`: the rows "Platform installations" and "Platform runs".

**Not verified:** on a lab.

## 2026-11-18: the platform run makes SDN objects; a test of the tenant path

**What changed:** `internal/platformlife` gains two responsibilities. (1) For a platform network of mode `routed`
the run itself makes Proxmox SDN objects (`network.go`): stage 3 creates the simple zone `pcplat`, a vnet and a
subnet and applies SDN, with the portal token, under the site's `sdn-apply` lock that tenant network changes take
(`Runner.SDNLock`, wired in `cmd/api/main.go`); `remove-seed` deletes them. Until now a run only read SDN. (2) The
tenant path test (`tenantprobe.go`, `platformlife.TenantProber`, routes
`GET|POST /admin/platform/installations/{id}/tenant-path-probe` in `internal/platform/admin/platform.go`, new
collection `platformTenantProbe`): outside a run and outside the preflight, it creates a throwaway tenant network
(`pve.Service.CreateNetwork`, the tenants' own call) and a throwaway VM in `pc-templates`, runs a command through
the QEMU guest agent, dials the load balancer range from the API process, and removes both. The preflight has a
row `bridge` and reads the NIC's ACL path. `proxmox-kamaji-cluster` 0.1.14 reads `proxmox.network.vlan`.

**Why:** on the one-node production site of v0.8.0 a tenant's connection to the platform network was dropped on
the node, and v0.8.2 could only warn (the `tenant-path` row); nothing opened the path or tested it. The platform
VLAN of that install needed a hand-made vnet.

**Diagrams:** none changed. No container or relation is added: the API already talks to Proxmox with the portal
token and to PostgreSQL. New inside the existing relations: the API process opens TCP connections to the
platform's load balancer range (it already reaches the seed and the cluster API on that network), and the portal
token writes SDN objects for the platform, not only for tenants. `c3-components.md`: the rows "Platform
installations" and "Platform runs".

**Not verified:** on a lab. Chart 0.1.14 is not published.

## 2026-11-18: worker repair in Managed Kubernetes

**What changed:** the Managed Kubernetes component gains worker repair. It writes the cluster chart's
`machineHealthCheck` values from the provider's setting (`ClusterDefaults.MachineHealthCheckValues`), deletes one
worker Machine on request (`kamaji.Service.ReplaceMachine`, the portal's one write on Cluster API objects; tenant
action `REPLACE_MACHINE` and `POST /admin/service/{id}/k8s-clusters/{clusterId}/machines/{machine}/replace`), and
measures each machine from its own progress. The operator's Machines view reads a failed worker's cloud-init
result through the Proxmox guest agent with the portal token: a new relation, admin handlers to the Proxmox API
for `agent/file-read`. The Helm chart `proxmox-kamaji-cluster` 0.1.14 renders a `MachineHealthCheck` per node
group of two or more machines; `proxcloud-platform` 0.1.3 and `deploy/mgmt-cluster/rbac.yaml` let the provider's
service account delete Machines and read MachineHealthChecks.

**Why:** in the production acceptance of 2026-11-18 two workers ran and never joined; nothing told the operator
why without a shell on the node, nothing retried, replacing them took raise-and-lower cycles and quota for one
more worker, and a new worker that joined cleared "needs attention" of the two that were stuck.

**Diagrams:** none changed. `c2-containers.md`: the row of the Helm chart `proxmox-kamaji-cluster` names 0.1.14.
`c3-components.md`: the Managed Kubernetes row names worker repair.

**Not verified:** on a lab. Neither chart version is published.

## 2026-11-18: tenant Kubernetes workers behind the VM firewall

**What changed:** `internal/cloud/pve` has a new `workerfw.go`, the VM firewall of a tenant Kubernetes cluster's
workers: a security group of the project per cluster, `k8s-<clusterId>`, which is also the switch, default-deny
inbound, and an IP filter on the cluster's reserved addresses. Each cycle of the sync job also brings the running
workers of protected clusters behind the VM firewall (`project.ReconcileWorkerFirewalls`). The admin API has
`/admin/service/{id}/k8s-clusters/{clusterId}/worker-firewall` (GET, POST, DELETE). No container or component was
added or removed.

**Why:** the cluster chart's NIC has no firewall flag and nothing secured the workers, so inside a project every
port of a worker (kubelet, NodePorts) was open and a worker could send with any address of its vnet; confirmed on
the production site.

**Diagrams:** none changed. `c3-components.md`: the rows "Networks and isolation" and "Sync job".

**Not verified:** on a lab.

## 2026-11-18: an upgrade run moves a platform between release BOMs

**What changed:** in "Platform installations" the plan (`internal/platformlife/plan.go`) now classifies the
differences of two BOMs (`Classify`: `chart`, `record only`, `refused`) and decides, with the start of a run
(`move`), which BOM an apply runs with; next to an unfinished upgrade it carries `replacement`. In "Platform runs"
there is an upgrade run: a target BOM on `POST …/runs`, `status.targetBom`, the rollout check before the cluster
chart's sync (stage 7), the wait for the tenants (stage 9) and the record per wave. No container or component was
added or removed.

**Why:** an apply had no way to name another BOM and the plan diffed the installed BOM against itself; a Retry
after a failed move would have written the old chart versions over components already moved; stage 7 passed
before Cluster API started a rollout.

**Diagrams:** none changed. `c3-components.md`: the rows "Platform BOM and renderers", "Platform installations"
and "Platform runs".

**Not verified:** on a lab.

## 2026-11-18: a break-glass kubeconfig of the platform cluster

**What changed:** `GET …/platform-kubeconfig` (`internal/platform/admin/platform.go`, `breakGlass`, shared with
`…/seed-kubeconfig`) and `platformlife.PlatformKubeconfig` (`internal/platformlife/seedaccess.go`). Outside a run
the API now also talks to the platform cluster: it reads the cluster's admin kubeconfig and CA from the seed into
memory, writes the service account `kube-system/proxcloud-break-glass`, a read-only ClusterRole and a Role in
`argocd` with their bindings, and returns a one-hour TokenRequest token of that account. The admin kubeconfig is
not stored and not returned; a token granted for longer than the hour is refused. The audit entry is
`BREAK_GLASS` with `operation: platform-kubeconfig`. The console's ready card reads the provider rows
(`GET /admin/service`) to show a Kubernetes provider without a version. No container or component was added or
removed.

**Why:** an installed platform showed no address and no way into either ArgoCD, and the one kubeconfig on offer
was cluster-admin on the seed (design package P4 item 1, decision 19; the provider gap of decision 51).

**Diagrams:** none changed. `c3-components.md`: the Platform runs row names the route and both kubeconfigs.

**Not verified:** on a lab.

## 2026-11-18: customer console, three read actions on the cloud action route

**What changed:** `internal/platform/project` answers `GET_SERVERS` on a NETWORK (`pveNetworkServers`, over
`pve.Service.VnetVMs`), `GET_CONSOLE_STATE` on a SERVER, and the bulk action `LIST_SHARE_WARNINGS` on a share
provider (`shareReachWarnings`), which reads the project's Proxmox providers. The customer console's shell
(`web/client/src/components/layout/AppShell.tsx`) applies the menu's service and feature check to routes. No
container or component was added or removed.

**Why:** the customer console defects of the production acceptance (D1, D9, D13, D15).

**Diagrams:** none changed.

**Not verified:** on a lab.

## 2026-11-18: a deleted tenant cluster is released by a durable job

**What changed:** a new durable job kind `kamaji.release/v1` (`internal/durablejobs/store.go`) and its runner
`project.KamajiReleaseRunner` (`internal/platform/project/cloud_kamaji_release.go`), started by `cmd/api/main.go`
with or without the job scheduler. A cluster delete and a project teardown queue one job per cluster; the runner
waits for the delete cascade (`kamaji.Service.FinalizeCluster`) and then runs the release the sync job's sweep
runs (`KamajiReleaseCluster`: the cluster's Proxmox token, addresses, dataset, Secrets). The sweep and the job
share `finalizeNamespace`, which now also waits for the cluster's Machines; the release refuses while a VM of the
cluster is left in the project's pool. No container was added; the Managed Kubernetes component gained the runner.

**Why:** the token of a deleted cluster stayed valid until a provider sync, which on an install without the
scheduler means until an operator started one (lab finding F57).

**Diagrams:** none changed. `c3-components.md`: the Managed Kubernetes row names the release job.

**Not verified:** on a lab.

## 2026-11-18: the managed-services Check reads the tenant-to-platform layout

**What changed:** `platformlife.Preflight` has a row `tenant-path` (`tenantPath` in
`internal/platformlife/preflight.go`). It reads, with the portal token, the SDN zones and vnets, the subnets of
the platform bridge when it is a vnet of a `simple` zone, and `/nodes/{node}/network` of the nodes that hold
platform machines (`pve.Client.IfaceAddress`); `pve.SDNZone` carries `exitnodes` and `platformlife.Site` the
exit nodes of the provider's default zone. The row is a warning or ok, never a failure, and writes nothing.

**Why:** on a node that translates tenant traffic and hosts a platform machine without routing the platform
network, tenant connections to the platform are dropped (production acceptance of v0.8.0). The Check now says
so before a tenant finds it. It reads the layout only; no component opens the path.

**Diagrams:** none changed. No container, component or relation is added: the preflight already reads the
Proxmox API with the portal token.

**Not verified:** on a lab.

## 2026-11-18: audit, a refused cloud create is an event; the mint Check reads child paths

**What changed:** the create dispatcher of `internal/platform/project` (`cloudCreate`, `cloudCreateFailed`) writes
`CLOUD_RESOURCE_CREATE` with outcome `FAILURE` for a create of any resource type that is refused or fails. Until
now an audit event followed a successful mutation only. `audit.AuditEvent` has `internalReason`, and
`audit.Filter.Operator` decides whether a query returns it: the admin readers set it, the organization and account
readers do not. `httpx.HTTPError` carries a `Cause`, which `httpx.WriteError` logs with the request id
(`httpx.LogCause`) and never writes to the caller; `upstreamErr` no longer logs by itself, and a handler that
answers such an error another way calls `httpx.LogCause` (the admin CSI migration).
`pve.KubeMintPrivileges(stores, zones)` reads the paths a mint writes (`platformlife.MintScopeOf` names them from
the provider), and the managed-services script and installer stage 10 write the mint role next to the portal's own
rows on a store, a zone or a vnet. No container or component was added or removed; the responsibility of the Audit
component grew by the failure event.

**Why:** on a production site every tenant Kubernetes create failed on a store whose own ACL row hid the mint
role, with a generic 502, a green Check and no audit event (acceptance findings F1, F3, A1).

**Diagrams:** none changed. `c3-components.md`: the Audit row names the failure event.

**Not verified:** on a lab.

## 2026-11-18: volume rows follow an attach and are reconciled after a disk is replaced

**What changed:** `Handler.ReconcileVolumeRows` (`internal/platform/project/cloud_writes_pve.go`) runs
`providers.Reconcile` on the project's VOLUME rows at the end of `REBUILD`, `RESTORE_BACKUP` and
`ROLLBACK_SNAPSHOT`, where an add-and-update sync ran or none at all; `RESIZE` gains the add-and-update sync.
When the reconcile cannot run, `REBUILD` archives the row of the boot disk `pve.Service.RebuildServer` reports
as destroyed. `Handler.AttachVolumeRow` has the row of a volume follow its disk onto another server
(`MarkMoving`, `ChangeExternalID`, then the disk's fresh data), as a retype's does; `pve.Service.AttachVolume`
answers the slot the disk landed in. The connection test and the managed-services preflight have a row `csi-vmid`
(`pve.Client.CSIVMIDCheck`, a read of `/cluster/nextid`), and `pve.Client.DeleteVM` leaves
`destroy-unreferenced-disks` out for VM id 9999. No container, component, relation or boundary changed, and no
Proxmox permission.

**Why:** on a site without the scheduled sync a rebuild left the row of the destroyed boot disk (quota counted
twice, production acceptance D3), an attach replaced the volume's row and lost the tenant's name and the
bill item (D4), and nothing said that a guest on VM id 9999 owns the names of the CSI volumes (A2).

**Diagrams:** none changed. `c2-containers.md`: the volume paragraph says that an attach follows and which
actions reconcile.

**Not verified:** on a lab.

## 2026-11-18: network DHCP flag from the live zone; onboot on the platform's machines

**What changed:** `pve.ZoneDHCP` and `pve.SubnetDetail(subnets, zone)` (`internal/cloud/pve/network.go`): a
NETWORK row's `dhcp` is true only when its subnet has a DHCP range and the zone, as Proxmox has it, runs a DHCP
server. The create (`pveNetFlags`), the sync and the subnet actions (`Service.NetworkDetail`) use it;
`ZoneConfig.NoDHCP` (`config.network.zones.<id>.dhcp: false`) makes `EnsureZone` create a simple zone without
DHCP. Platform runs: stage 7 ends with `startAtBoot`, which sets `onboot` on the installation's VMs with the CAPI
token, and the preflight has a row `machines`. No container, component, relation or boundary changed, and no
Proxmox permission: the CAPI token already holds `VM.Config.Options` on both platform pools.

**Why:** a network in a simple zone without DHCP answered `dhcp: true` (acceptance finding F2), and after a node
reboot only the seed started.

**Diagrams:** none changed. `c4-code.md`: the network table has `ZoneDHCP`, `pveNetFlags`, `SubnetDetail` and
`NetworkDetail`. `c3-components.md`: the Platform runs row names `startAtBoot` and the `machines` row.

**Not verified:** on a lab.

## 2026-11-18: P3, a release carries the BOMs of earlier releases

**What changed:** the component "Platform BOM and renderers" also holds the BOMs of earlier releases from 0.8.0
on (`deploy/platform/previous/<release>.yaml`, `platformlife.Previous`, `Lookup`), found by the sha256 an
installation records. Plan, preflight, apply and remove read the BOM that installed the platform and not the one
of the running release. No container, relation or boundary changed.

**Why:** an installed platform stays on the BOM that installed it; before, a release carried one BOM and refused
the platforms of every other release (`bom_unsupported`).

**Diagrams:** none changed. `c3-components.md`: the row "Platform BOM and renderers" names the previous BOMs,
`Previous` and `Lookup`.

**Not verified:** on a lab. No apply was run against a platform that v0.8.0 installed.

## 2026-11-17: VM inventory, retirement no longer needs a view of every guest

**What changed:** the proof before a cached SERVER, VOLUME or IMAGE row is retired
(`internal/cloud/pve/vm_inventory.go`). `vmGone` replaces the ACL proof and the by-id config reads: the row's VMID
is free in the whole cluster (`GET /cluster/nextid?vmid=`), or the VM that holds it is one the token reads in
another pool under another SMBIOS UUID. "Free" is only a 2xx that carries the asked id (`Client.VMIDFree`). `completeVMVisibility` (self `Sys.Audit` on `/access`, the full ACL tree,
propagated `VM.Audit` on `/vms`, `/pool` and every ACL path under them) is now called by the public address
release only. `cloud.InventoryUntrustedError` prints its cause, so the sync's warning names the path or the VMID.
"Publish on all nodes" answers `next: blocked` where it answered `done` on a failed step. No container, component,
relation or boundary changed, and no Proxmox permission: `/cluster/nextid` is open to any authenticated user and
was already called by the template updates.

**Why:** the documented grants give the provider's token no ACL on `/vms` or `/access` and `NoAccess` on the
fenced pools, so the ACL proof never passed and no row was ever retired (lab finding F60). What the proof has to
show is that the VM is gone, and Proxmox answers that without any right to see other guests.

**Diagrams:** none changed. `c4-code.md`: the VM inventory table has `vmGone` and what `completeVMVisibility` is
still for.

**Not verified:** on a lab. A VMID taken by a guest the token cannot see keeps the old row and stops that
project's sync until the guest is gone. The address release still never passes on the documented grants.

## 2026-11-17: scheduler, memory of VMs the token cannot audit

**What changed:** `pve.CommittedMem` (`internal/cloud/pve/scheduler.go`) is the memory taken on a node: the larger
of the configured memory of the running VMs in the token's VM list and the node's used memory from `GET /nodes`,
plus the VMs of that list that do not run and the VMs that are decided and not made yet. `pve.PickNode` (servers, failover targets, Kubernetes workers through
`pve.PlaceReplicas`) and the scale-down order of the kamaji placement read it. No container, component, relation
or boundary changed, and no Proxmox permission: both reads were already made.

**Why:** the VM list lacks every VM the token may not audit, on a managed-services install the platform's own
machines, so their nodes read as free (lab finding F58).

**Diagrams:** none changed. `c3-components.md`: the Scheduler row names `CommittedMem`.

**Not verified:** on a lab. The vCPUs of VMs the token cannot audit are still not counted. On a node with such
VMs a running visible VM counts with the memory it uses, not its size.

## 2026-11-17: P3, the platform BOM pins cluster chart 0.1.13 and platform chart 0.1.2

**What changed:** `deploy/platform/platform-bom.yaml` names `proxmox-kamaji-cluster` 0.1.13 (`sha256:ee05c59f...`)
for the platform cluster (`pc-platform`) and for new tenant clusters (`tenantCharts.kubernetes`), and
`proxcloud-platform` 0.1.2 (`sha256:765e6f48...`) for `capi`, `capi-tenant` and `platform`, both with the digest
ghcr.io serves. No entry has `upgradeFrom`. No container, relation or boundary changed.

**Why:** both charts were published from their tags. A new managed-services install registers its Kubernetes
provider with `chartVersion` 0.1.13, the first chart on which node group replicas are placed by free capacity, and
its provider service account can read Machines, ProxmoxMachines and ProxmoxClusters, which the provisioning reasons
need. With the values of the platform cluster, 0.1.13 renders the same objects as 0.1.12.

**Diagrams:** `c2-containers.md`: the `platchart` node of the delivery diagram no longer says "nothing applies it
yet", and the row of chart `proxcloud-platform` names the BOM components that apply it (`capi`, `capi-tenant`,
`platform`) and 0.1.2 as published and pinned, instead of "not published". Both were stale since the BOM first
pinned the chart. The row of the cluster chart names 0.1.13 as the pinned version. No node or edge was added or
removed.

**Not verified:** either chart on a cluster. A platform installed from the previous BOM is refused
(`bom_unsupported`): Remove and install again. Kept as it is, its Kubernetes provider stays on `chartVersion`
0.1.12 until the operator sets it, and its provider ClusterRole stays the one of chart 0.1.1 (the `platform`
Application self-heals it), so its clusters show no provisioning reason.

## 2026-11-17: managed Kubernetes, node group replicas placed by free capacity

**What changed:** cluster chart `proxmox-kamaji-cluster` 0.1.13 reads a per-group `machinePlacement`; the kamaji
create and node group paths (`internal/platform/project/cloud_kamaji_placement.go`) decide it from a snapshot of the
Proxmox provider (nodes, VMs, storage per node) with the server scheduler's inputs (`pve.PickNode`), under one lock
per compute provider. No container, relation or boundary changed: the project handlers already read the Proxmox API
for a server create and wrote the cluster's Application.

**Why:** on sites without shared storage the chart's even split put replicas on full nodes, where they hung.

**Diagrams:** none changed.

**Not verified:** on a lab. Chart 0.1.13 was not published at the time of this entry; the BOM pins it since the
entry above.

## 2026-11-17: managed Kubernetes, provisioning reason and "needs attention"

**What changed:** the kamaji status sync (`internal/cloud/kamaji/progress.go`) reads three more kinds on the
management cluster, `Machine`, `ProxmoxMachine` and `ProxmoxCluster`, and stores a reason code per unsettled node
group and a cluster-level attention entry in the cached `KUBERNETES_CLUSTER` row. One admin route reads the same
objects live (`GET /admin/service/{id}/k8s-clusters/{clusterId}/machines`). The provider ClusterRole
(`deploy/mgmt-cluster/rbac.yaml`, chart `proxcloud-platform` 0.1.2) gains `get` and `list` on them. No container or
boundary changed: the relation ProxCloud API to the management cluster's Kubernetes API reads more kinds.

**Why:** a cluster whose worker never joined read PROGRESSING for ever with no reason (lab, 2026-11-17).

**Diagrams:** none changed; the read is on the existing "reads cluster status" relation of C2 and C3.

**Not verified:** on a lab. The CAPMOX reasons and the insufficient-memory message were read from its source at
v0.9.2.

## 2026-11-17: P3, the platform BOM pins the re-exported Ubuntu 26.04 images

**What changed:** `deploy/platform/platform-bom.yaml` names the Kubernetes 1.35.10 node image
`ubuntu-2604-k8s-1.35.10-20261116181221-72f0eaa3d0d4` (`sha256:62de4378...`) and the seed image
`ubuntu-2604-os-20261116170652-72f0eaa3d0d4` (`sha256:d598846a...`), both as ghcr.io serves them. The published
images table, the known-issue texts and the affected-tag table (now all ten tags) follow. No container, relation or
boundary changed.

**Why:** the images pinned before have the stale ext4 orphan-file field (a root that goes read-only at a reboot), and
the earlier node image lacks the AppArmor sysctl without which no PostgreSQL database starts. Both fixes are in the
images exported from `72f0eaa`.

**Diagrams:** none changed.

**Not verified:** a platform installed from these images on a lab; a VM booted from them outside the export's cold
boot. A platform installed from the previous BOM is refused (`bom_unsupported`) and runs on affected images: repair
its VMs, or Remove and install again.
## 2026-11-16: P3, the platform BOM pins cluster chart 0.1.12

**What changed:** `deploy/platform/platform-bom.yaml` names `proxmox-kamaji-cluster` 0.1.12 with the digest ghcr.io
serves (`sha256:e44ba2cb...`), for the platform cluster (`pc-platform`) and for new tenant clusters
(`tenantCharts.kubernetes`). No container, relation or boundary changed.

**Why:** the chart was published from its tag, so a new managed-services install can get the kubelet `node-ip` and
the longer kube-vip lease. The tenant pin moves with it: 0.1.12 renders tenant clusters as 0.1.11 does, the
installer already registers providers with the chart's source version, and one version of the chart per BOM keeps
the published package list of the release to one entry.

**Diagrams:** none changed; the row of the cluster chart in `c2-containers.md` no longer says 0.1.12 is not tagged.

**Not verified:** chart 0.1.12 on a cluster. A platform installed from the previous BOM is refused
(`bom_unsupported`): Remove and install again.
## 2026-11-16: P3, review of the L7, L11 and seed-reboot fixes

**What changed:** no container, relation or boundary. The smoke test refuses a Kubernetes node template with a
Proxmox cloud-init drive on another slot than `ide0` before it clones (`template_mismatch`); the preflight row
`tenant-network` reads the default zone's `dhcp` field in Proxmox (one more read with the portal token) and falls
back to the configured kind only for a zone not made yet; a tenant cluster upgrade to a version the provider does
not offer is refused in the image rotation, an empty version set included; a seed credential rotation that failed
after the store committed writes its audit entry with outcome `FAILURE`; the shared database limit text takes a
minimum.

**Why:** the smoke test is the only gate before a node image reaches tenant clusters, and their provider has no
slot check; the row claimed more than the create path does (shared workers, a simple zone without DHCP, a live zone
with DHCP); the upgrade kept the hole the create had; the one rotation outcome that leaves old tokens alive had no
audit entry.

**Diagrams:** none changed.

**Not verified:** all of it on a lab.

## 2026-11-16: P3, findings of the L7, L11 and seed-reboot lab checks

**What changed:** no container, relation or boundary. The template-updates smoke test adds a Proxmox cloud-init
drive to its own clone when the template has none; a Kubernetes cluster create is refused while its provider offers
no version; the platform preflight has a warning row `tenant-network` (a `simple` default zone); the seed
credential rotation writes its own audit entry (`ROTATE_CREDENTIAL`) and the audit middleware skips that route; the
live read of a ready installation carries `code: seed_api_unreachable` and a message that names the seed's VM; the
database size refusals read "at least 1". Image build: a Kubernetes node image of Ubuntu 26.04 gets
`kernel.apparmor_restrict_unprivileged_unconfined = 0`, and the export's cold-boot check requires it.

**Why:** stage 7 tells an operator to delete a node template's cloud-init drive when it is not on `ide0`, and the
smoke test then failed on cloud-init `disabled`, so the version could never be published; a provider registered
with no version let a create through to the network check; nothing told the operator that tenant clusters cannot
use a zone with DHCP; the rotation's audit row read `CREATE`; a seed whose API was gone left the installation
`ready` with one fixed sentence and no recovery path in the guide; and on the BOM's node image (kernel 7.0.0-43)
AppArmor denies signals between the processes of one container, so no PostgreSQL database starts (Launchpad
2172640).

**Diagrams:** none changed.

**Not verified:** all of it on a lab. The node image is not rebuilt and the BOM still names the one of 2026-11-14;
the sysctl is the workaround of containerd issue 14485 and pull request 14487 (the Launchpad report did not test
it) and has not run on our nodes. The cause of the seed's ext4
error after one reboot is not known and nothing was changed for it.

## 2026-11-16: P3, findings of the first finished lab run (M0): start-up refusals are passing errors

**What changed:** how the platform runner (`internal/platformlife`) reads an answer of a cluster. A Kubernetes
`401` or `403` from the seed or the platform cluster is a passing error at first and a refusal at the fifth look
on end that ends so (`Stage.Refused` counts them); it was a refusal at once. A run ended before its stages sets the stage it stood at `failed`. A Remove's stages keep
items for what was deleted, left and not checked. Chart `proxmox-kamaji-cluster` 0.1.12, kubeadm mode only: the
control plane's kubelet gets `node-ip` from its prepare script, and kube-vip's lease is 60/40/5 s; the installer's
`services-cluster.yml.j2` carries the same. No container, relation or boundary changed.

**Why:** an API server refuses a good credential for some seconds after it starts (401, an RBAC 403 with or
without its `not found` list, an admission plugin's `not yet ready`), no text or `/readyz` tells that from a revoked
token, and a real refusal must not wait for a stage's 60 minutes; the seed's k3s restarts when its disk is slow; the run of attempt 5 ended `seed_api_unreachable` on such an answer and needed a Retry.

**Diagrams:** none changed; the row of the cluster chart in `c2-containers.md` names 0.1.12.

**Not verified:** chart 0.1.12 on a cluster (not tagged and not in the BOM at the time of this entry); the changed runner against a seed that
restarts on a lab.

## 2026-11-16: PR #282 (P3): the BOM and stage 40 take the third-party charts from the chart mirror

**What changed:** which registries the platform's clusters reach for charts. The BOM
(`deploy/platform/platform-bom.yaml`) names `ghcr.io/mutex-solutions/charts-mirror` as the source of all
nine third-party charts (argo-cd, cert-manager, cilium, metallb, cloudnative-pg, proxmox-csi-plugin,
kamaji-crds, kamaji-etcd, kamaji), each at an exact version and with the manifest digest of the
`charts-mirror-v1` run, which published them on 2026-11-16. So the seed and the workload cluster
pull every chart from `ghcr.io` and no longer reach `charts.jetstack.io`,
`helm.cilium.io`, `metallb.github.io`, `cloudnative-pg.github.io`, `clastix.github.io`,
`ghcr.io/argoproj` or `ghcr.io/sergelogvinov` for a chart; the image registries those charts pull from
are unchanged. `kamaji` and `kamaji-crds` are version `26.11.2-edge` and no longer `0.0.0+latest`.
`proxcloud-platform` 0.1.1 is published and pinned by digest, so no BOM entry is `pending`. The
installer's stage 40 takes its ArgoCD HelmChart and its cert-manager Application from the mirror as well
(cert-manager as an OCI source); its other Applications keep their upstream repositories. This
supersedes one sentence of the PR 19 entry below, "the BOM, and so ArgoCD, still takes these charts from
upstream", and its "Not verified: any push": the push ran, and `bom-verify` reads all nine packages
anonymously. That entry is kept as written.

**Why:** design §12 Q2b and ADR 0009 A6. One OCI registry that serves what CI checked, and an exact
Kamaji chart version, without which the release gate refuses the BOM. The mirror holds third-party
content that exists before the BOM names it, so the BOM validation no longer accepts `pending` for a
mirror chart in a `-dev` BOM; our own packages keep that allowance.

**Not verified:** no cluster has pulled from the mirror; no run of this path has finished on a lab.
ArgoCD pulls by version, not by digest, so a version replaced in the mirror between two CI checks would
be installed.

**Views updated:** [C2 containers](c2-containers.md) (CI row: the mirror is published and is the BOM's
source). No diagram changed.

Files: `deploy/platform/platform-bom.yaml`, `deploy/platform/charts-mirror.yaml`,
`internal/platformlife/bom.go`, `internal/platformlife/bom_test.go`,
`internal/platformlife/testdata/render-seed-argocd.golden.yaml`,
`.github/scripts/tests/test_bom_verify.py`, `installer/playbooks/group_vars/all/versions.yml`,
`installer/playbooks/templates/argocd-helmchart.yml.j2`,
`installer/playbooks/templates/apps-operators.yml.j2`, `docs/ci-release.md`, `docs/managed-services.md`,
`docs/api.md`, `docs/adr/0009-managed-services-platform-lifecycle.md`, `CHANGELOG.md`.
## 2026-11-16: The portal mints tokens for its two service users only

**What changed:** no container and no relationship, so no diagram. The Proxmox rows behind
"Portal API to Proxmox: mint the per-cluster token" are narrower. `User.Modify` moved out of
`ProxCloudKubeMint` into a role of its own, `ProxCloudKubeToken`, granted on
`/access/groups/proxcloud-kube` (a new group holding `capmox@pve` and `csi@pve`) instead of
`/access/groups`; `ProxCloudKubeMint` keeps `Permissions.Modify` on `/storage`,
`/sdn/zones` and `/nodes` and leaves `/pool`, where the portal writes the cluster token's
rows with its own `ProxCloudPlatform` rights. The setup script and installer stage 10 write
the group and the row and remove the old rows; the preflight gains the row `mint-scope` and
the connection test a warning of the same name (`pve.KubeMintForbidden`). The row in
[c2-containers.md](c2-containers.md) "Services cluster to Proxmox" says so.

**Why:** PVE takes `User.Modify` on `/access/groups` for every user of the cluster. The lab
drill of 2026-11-16 (PVE 9.2.26) showed the portal token creating an API token for
`root@pam`, which ADR 0009 A8 had not described or accepted. On a group's path the right
covers that group's members only. `Permissions.Modify` on `/pool` served no product call
and let a stolen token write any role on every pool.

**Views updated:** none (one relationship row of C2, text only).

## 2026-11-16: Correction to the PR 15 (P3) entry: nothing upgrades the platform in place

**What changed:** nothing in the code paths the diagrams show, and no diagram. The PR 15 entry below
says under "Why" that the platform has to be "built, upgraded in place and removed" by the job. The
job builds, repairs and removes. It does not upgrade: a release embeds one BOM
(`internal/platformlife/plan.go`, `embeddedBOM`), an apply on an installed platform runs with the
installed BOM, and `POST …/runs` answers `409 bom_unsupported` when that is not the embedded one. The
entry is kept as written; this one corrects it.

**Why:** the sentence described the design (§7), not what PR 15 delivered, and the console repeated it
as an upgrade path that does not exist. The upgrade between BOMs is planned for a later release.

**Views updated:** none.

## 2026-11-16: PR 19 (P3): the chart mirror flow

**What changed:** a new workflow, `charts-mirror.yml`, with its script `.github/scripts/charts_mirror.py`
and its manifest `deploy/platform/charts-mirror.yaml`. CI gains one flow to GHCR: on a
`charts-mirror-v*` tag on a commit of `main`, the nine third-party charts of the platform BOM are
fetched from their upstream repositories as pinned (seven unchanged; `kamaji` and `kamaji-crds` packaged
from the upstream git tag at an exact version) and pushed to `ghcr.io/mutex-solutions/charts-mirror`.
The publish job is the only one with `packages: write`; fetching runs without the registry login. A pull
request runs the same fetch, verification and packaging and pushes nothing. No container of the running
system changes: the BOM, and so ArgoCD, still takes these charts from upstream.

**Why:** design §12 Q2b and ADR 0009 A6. Kamaji's chart exists upstream only as `0.0.0+latest`, which a
release tag refuses, and a chart changed upstream behind the same version is caught by CI only. A mirror
that by rule one workflow writes, and in which that workflow does not push over a served version, gives
ArgoCD one OCI registry that serves what CI checked. The rule is the script's: GHCR moves a tag on push,
and a tag push runs the workflow file of the tagged commit, so who can publish is decided by repository
settings (owner actions in `docs/ci-release.md`, "Limits of the gate"). The BOM switches in a later PR,
because the packages exist only after the workflow has run on a tag; that PR also moves the installer
templates and the tests tied to the BOM (listed in `docs/ci-release.md`, "Order of use").

**Not verified:** any push; the publish job has only run against a fake `helm` in unit tests. The dry
run ran against the real registries. The owner settings were not checked.

**Views updated:** [C2 containers](c2-containers.md) (CI diagram: `charts-mirror.yml` node and its edge
to GHCR; CI row).

Files: `.github/workflows/charts-mirror.yml`, `.github/scripts/charts_mirror.py`,
`.github/scripts/tests/test_charts_mirror.py`, `deploy/platform/charts-mirror.yaml`,
`docs/ci-release.md`, `docs/adr/0009-managed-services-platform-lifecycle.md`, `CHANGELOG.md`.

## 2026-11-16: PR 15 (P3): platform stages 6 to 11, the cluster part of Remove, live read, break-glass and rotation

**What changed:** `internal/platformlife` gains stages 6 to 11 of an apply (`cluster.go`), the cluster
part and the seed-lost mode of a remove (`remove.go`) and what the routes do on a ready seed outside a
run (`seedaccess.go`); the stop at stage 6 is gone. Three flows are new. The API now writes to the
seed's k3s API beyond the bootstrap: the ArgoCD HelmChart, AppProjects, repository Secrets,
Applications (and a sync operation where a clusterctl hook has to run again), the CAPI token's Secret,
MachineDeployment and Cluster deletes, and ArgoCD's cluster Secret for the workload. The API calls the
workload cluster's API with the admin kubeconfig Cluster API keeps on the seed, read per run into memory
only: the `argocd-manager` service account and its `TokenRequest`, the CSI token's Secret, nodes,
PersistentVolumes, the clusterctl inventory, the providers' service-account token and, at Remove, the
tenant Applications. And the run writes provider rows: `PlatformRegister` creates or adopts the
Kubernetes and Databases providers through the body factored out of `externalServiceCreate`,
`PlatformDisable` sets them `DISABLED` at Remove. On Proxmox, the CAPI token also deletes the VMs of
`proxcloud-system` tagged for the installation (seed-lost mode only), and the CSI token is used by the
API for the first time, to delete the recorded volumes. New routes: `GET …/installations/{id}?live=1`,
`GET …/seed-kubeconfig`, `POST …/seed-credential/rotate`; `POST …/runs` takes `confirm`.

**Why:** design §4.2 rows 6 to 11, §4.6, §5 and §11 row 15: the platform has to be built, upgraded in
place and removed by a job that resumes after a crash, and the credentials it creates have to stay
where §5 puts them. The seed ArgoCD's token for the workload is in the seed's cluster Secret only, the
workload admin kubeconfig is never stored, the break-glass token is stored nowhere and its audit entry
has no field for it, and a rotation deletes the old token Secret only after the new credential is
stored and proven.

**Not verified:** nothing here has run against a real k3s, ArgoCD, Cluster API or Proxmox. The tests use
a fake Kubernetes API for the seed and the workload, a fake PVE API and in-memory stores; the PostgreSQL
tests of the rotation's store and of the typed confirmation were compiled, not run (see the review
fixes below). The gate reads
ArgoCD's `status.sync.comparedTo.source` and `status.operationState.phase` and starts a
sync by patching `operation` onto the Application; the inventory read assumes clusterctl's `Provider`
fields; the volume sweep assumes proxmox-csi handles of the form `region/node/storage/volume`. Each is
owed a lab check.

**Review fixes (same PR):** stage 9's deadline starts again only when the run reaches a wave for the
first time, because every acquisition walks the waves from the first and the deadline otherwise never
fired; the gate compares `status.sync.comparedTo.source` with `spec.source`, so a status computed for
other values of the same chart version does not pass; stage 7 reads the conditions of the ProxmoxCluster
and the ProxmoxMachines for `capmox_auth_failed`; `PlatformRegister` lists and inserts in one transaction
under `platform-run:<id>`, so two runners cannot both create a row, and adopts
`database.engines.postgresql.replicas`; a rotation deletes the token Secret it created when it stops
before the store, and stage 6 deletes every portal token Secret but the stored one; the cluster part of a
remove clears `status.clusters` and `status.volumes` when it is done; `GET …/seed-kubeconfig` answers
`503` without an audit service and sends `Cache-Control: no-store`. Not verified on a lab: the
`comparedTo.source` equality on a real ArgoCD, and the condition messages CAPMOX sets on a refused token.
The PostgreSQL tests of this PR ran against a local container.

**Views updated:** [C3e managed services](c3-components.md#c3e-managed-services-and-object-storage)
(`platformlife` and PVE node labels, new workload API node, edges to the seed API and the workload API,
"Platform runs" row).

Files: `internal/platformlife/{cluster,remove,seedaccess,runner,run,job,stages}.go`,
`internal/platform/admin/{platform,externalservicemut}.go`, `cmd/api/main.go`, `docs/api.md`,
`CHANGELOG.md`.
## 2026-11-15: CI verifies the platform BOM

**What changed:** a new workflow, `bom-verify.yml`, and a `bom-verify` job in `docker.yml`
run `.github/scripts/bom_verify.py`, which compares every pin of
`deploy/platform/platform-bom.yaml` with what ghcr.io, the chart repositories and the k3s
download URLs serve (anonymous, read-only). On a `v*` tag the job runs with `--release` and
the image builds wait for it; `helm.yml` runs the same check before it pushes the app chart. The BOM now pins the four packages this repository publishes
by digest. No container, external system or trust boundary changes: CI already pulled from
ghcr.io, and the job has a read-only token and no secret.

**Why:** the portal cannot resolve third-party digests and ArgoCD pulls charts by version,
so CI is where a moved tag or a release with an unpinned package is caught (P3 design §3.1).

**Views updated:** [C2 containers](c2-containers.md) (CI row of the deployment table)

## 2026-11-15: Renderers of the managed-services platform

**What changed:** `internal/platformlife` gained pure renderers (no PVE or Kubernetes call)
for the in-platform path of ADR 0009 (P3 design §4.2 to §5): the seed's k3s server CA and
tokens, the NoCloud files of its CD (cloud-init user-data with the CA, k3s pinned by sha256
from the BOM, a one-shot bootstrap manifest whose 3-hour token can read one Secret, and
cloud-init turning itself off; meta-data, vendor-data and network config through
`pve.RenderSeed` and `pve.RenderNetworkConfig`), the workload cluster's
`proxmox-kamaji-cluster` values in kubeadm mode with the node groups, the seed ArgoCD's
HelmChart, AppProject `proxcloud-platform`, locked `default`, OCI repository entries and one
Application per BOM component, the seed's `pc-platform-pve` and the workload's
`proxmox-csi-plugin` Secrets, and the Kubernetes and Databases provider bodies.
`deploy/embed.go` also embeds `deploy/{mgmt,dbaas}-cluster/argocd-health.yaml` (the API
image copies both) so the workload ArgoCD's values carry the tenant health checks that
installer stage 50 patches into `argocd-cm`. No container, external system, trust boundary
or flow changes: nothing calls the renderers until the platform job lands, and the
credentials they place are the ones design §5 already assigns.

**Why:** the job's stages need deterministic, testable objects before they apply anything,
and the rules that keep secrets out of Applications and user-data, keep the provider bodies
equal to stage 60's and keep the Applications inside the `proxcloud-platform` chart's
contract are checked here, in one package, by goldens and tests.

**Views updated:** [C3e managed services](c3-components.md#c3e-managed-services-and-object-storage)
(`platformlife` node label and table row).
## 2026-11-15: PR 14 (P3): the platform run job, seed stages 1 to 5 and the seed part of Remove

**What changed:** `internal/platformlife` gains the durable job of a managed-services run (kind
`platform.run/v1`, `job.go`), its runner (`runner.go`) and stages 1 to 5 of an apply plus the seed part
of a remove (`stages.go`); `POST|GET …/installations/{id}/runs[/{runId}][/cancel]` start, read and cancel
runs (`internal/platform/admin/platform.go`), and `/admin/durable-jobs` refuses to replay one. The runner
is wired in `cmd/api/main.go` next to the other job runners and starts only with
`PROXCLOUD_PLATFORM_ENABLED` and `PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED`. Two flows are new: the API writes
to Proxmox with the pasted `capmox@pve!capi` token (clone into `proxcloud-seed`, VM config and firewall
through the new `pve.AddVMFirewallRule`, upload and delete of the `pcplat-<id>-g<n>.iso` CD, stop and
delete of the seed), and the API calls the seed's k3s API on 6443 over TLS pinned to the CA it generated
for that seed (`kamajik8s.Client.Readyz`, the token Secret read with the bootstrap token, the access
review and the bootstrap cleanup with the stored service-account token). Stage 2 enqueues image imports
through Template updates with the run as the audit actor. Stages 6 to 11 are listed but end the run with
`stage_unavailable`.

**Why:** design §4.1 to §4.6 and §11 row 14: the seed has to exist, be reachable only from the API sources
and hold a credential the portal stored before the platform stages (PR 15) can run on it, and every step
has to survive a crash, a lost lease or a cancel without leaving a second VM or a CD with secrets behind.

**Not verified:** nothing here has run against a real Proxmox or k3s; the tests use a fake PVE API, a fake
seed API and in-memory stores, and PostgreSQL for the run routes, the start lock, Defer and the replay
refusal. Stage 5 detaches the CD from the running seed and then deletes the ISO it had attached; on a real
PVE an IDE CD removed from a running VM may stay a pending change, so that the store then stops listing the
volume is proven on the fake only.

**Views updated:** [C2 containers](c2-containers.md) (trust boundaries: "API to Proxmox" row) and
[C3e managed services](c3-components.md#c3e-managed-services-and-object-storage) (`platformlife` and PVE
node labels, new seed API node and edge, new "Platform runs" row).

Files: `internal/platformlife/{job,runner,stages,run}.go`, `internal/durablejobs/store.go`,
`internal/platform/admin/{platform,durable_jobs,handler}.go`, `internal/cloud/pve/firewall.go`,
`internal/cloud/kamajik8s/client.go`, `internal/config/config.go`, `cmd/api/main.go`, `docs/api.md`,
`docs/architecture/c4/{c2-containers,c3-components}.md`.
## 2026-11-15: Managed-services installations and their credentials in the API

**What changed:** `internal/platformlife` gains the installation record of the managed-services
platform and its routes under `/api/v1/admin/platform/installations` (`internal/platform/admin/platform.go`),
behind `PROXCLOUD_PLATFORM_ENABLED` (off by default: the routes answer `404 platform_disabled`). Three
new collections in the portal's PostgreSQL: `platformInstallation` (spec and status, one per Proxmox
provider), `platformSecret` (the pasted `capmox@pve!capi` and `csi@pve!csi` secrets, sealed with the
data key as `cephcred` does, never returned or audited) and `platformRun` (the run record, unused until
the job exists). A new credential crosses the API-to-Proxmox boundary: the preflight
(`POST …/{id}/preflight`) calls the PVE API at the provider's stored address with the portal token and
both platform tokens, reading permissions, storage and the cluster firewall only, through the new
`(*pve.Service).CheckIsolation` among others. No container, external system or key flow is added; no
job kind is registered, so nothing writes to Proxmox with the platform tokens.

**Why:** the in-platform path (ADR 0009, design §3 and §5) needs the record, the credentials and the
checks before its runner can build anything, and the credentials need a store no read can return. The
API now holding two more PVE tokens is a trust-boundary change, so the C2 row says what they reach and
that today they only read.

**Views updated:** [C2 containers](c2-containers.md) (trust boundaries: "API to Proxmox" row) and
[C3e managed services](c3-components.md#c3e-managed-services-and-object-storage) (`platformlife` node
renamed, edge to the PVE API, new "Platform installations" row).

Files: `internal/platformlife/{installation,store,run,preflight,plan}.go`, `internal/platform/admin/platform.go`,
`internal/platform/admin/{handler,audit_mw}.go`, `internal/platform/audit/diff.go`, `internal/cloud/pve/network.go`,
`internal/config/config.go`, `cmd/api/main.go`, `docs/api.md`, `docs/architecture/c4/{c2-containers,c3-components}.md`.
## 2026-11-15: Platform tokens narrowed to the platform pools

**What changed:** the Proxmox credentials of the services cluster reach less. Installer
stage 10 (`split_acls`) now grants `capmox@pve!capi` `ProxCloudCAPI` on the services pool
instead of `/pool`, and `csi@pve!csi` `ProxCloudCSI` on the services pool and its boot store
instead of `/pool` and `/storage`; both users get a row of their own on that pool. The
setup script route gains `managedServices=true`, which writes the same rows for a Compose
site, the portal token's mint grant, and the new pool `proxcloud-seed` for the seed VM of
managed services, where the portal token and every `csi@pve` token get `NoAccess`. That
fences the seed VM only: its disk sits on the boot store, where `csi@pve!csi` holds
`Datastore.Allocate`, which in PVE opens every volume on the store. The rows are
`pve.ManagedACLs`; a test keeps them equal to stage 10.

**Why:** both tokens only ever work on the services cluster, but held every tenant pool and
store, and a stolen portal token with `Permissions.Modify` on `/pool` could have widened
them further on the platform VMs. A more specific row wins in PVE, so the users' own rows
on the platform pools fence them against a later `/pool` grant. The remaining reach of that
mint grant on `/pool` (other users without a row there) is accepted for M1. It also holds
`Permissions.Modify` on `/storage`, so a stolen portal token can grant itself
`Datastore.Allocate` on the boot store and read every disk there, the seed's included,
through a tenant VM; no row closes that in M1. ADR 0009 accepts both reaches for M1 (A2
"Limit", A8); a store of the seed's own, which would fence its disk from the CSI token, is a
change of its own. Lab check L1 measures each of them. Existing sites keep their broad token rows until removed by hand,
because stage 10 only adds rows.

**Views updated:** [C2 containers](c2-containers.md) (trust boundaries: new "Services
cluster to Proxmox" row).
## 2026-11-15: Cluster chart kubeadm mode for the platform cluster

**What changed:** chart `proxmox-kamaji-cluster` 0.1.11 has a second control-plane kind,
`controlPlane.kind: kubeadm`, for the platform's own workload cluster of managed services
(ADR 0009). It renders a `KubeadmControlPlane` with one replica on one PVE node, with the
kube-vip static pod, prepare script, provider-id kubelet argument and certSANs of installer
stage 50's services cluster, the endpoint on the `ProxmoxCluster`, and `PodNodeSelector` and
`PodTolerationRestriction` next to `NodeRestriction`. It skips the CAAPH add-ons, the
ClusterResourceSet, the services-side CSI controller and the Gateway API carriers; the node
groups are the tenant ones. The default `kamaji` renders byte-identical output for tenant
values. Nothing renders kubeadm mode yet, and the 0.1.11 tag is not cut.

**Why:** the managed-services design reuses this chart for the platform cluster, so both the
installer path and the in-platform path end in the same ArgoCD Application shape instead of a
second cluster template. The chart element's scope grows; no running flow, credential or
network path changes until the platform job uses it.

**Diagrams updated:** [C2c build and delivery](c2-containers.md#c2c-build-and-delivery) (chart
element) and the [container table](c2-containers.md#container-table) (chart row).

Files: `deploy/charts/proxmox-kamaji-cluster/{Chart.yaml,values.yaml,templates/*}`,
`internal/cloud/kamaji/{chart_golden_test.go,chart_kubeadm_test.go,testdata/}`,
`deploy/charts/README.md`, `docs/architecture/c4/c2-containers.md`.
## 2026-11-15: Kubernetes API client gains cluster-scoped apply, TokenRequest and access review

**What changed:** `internal/cloud/kamajik8s` gained four calls: `ApplyClusterScoped`
(server-side apply of a cluster-scoped kind such as a ClusterRoleBinding; it refuses an
object with a namespace), `CreateServiceAccountToken` (TokenRequest; returns the expiry the
API server granted), `CanI` (SelfSubjectAccessReview) and `BuildKubeconfig` (server, one CA,
bearer token, no client certificate; refuses a non-https server). Nothing calls them yet.

**Why:** the managed-services job (P3 design §4.2 stages 5 and 8, §5) must bind
`argocd-manager` to cluster-admin on the workload, give the seed ArgoCD a token that no
Secret on the workload holds and that deleting the account revokes, check a stored seed
credential before using it, and build the seed and provider kubeconfigs. `ApplyCR` and
`ApplyCore` are namespaced only. No container, trust boundary or flow changes until a caller
lands.

**Views updated:** [C3 components](c3-components.md) (Kubernetes API client row).
## 2026-11-15: Cluster API provider image built by CI

**What changed:** a new workflow, `clusterctl.yml`, builds the `proxcloud-clusterctl` image
(`deploy/clusterctl`: clusterctl, kubectl and the Cluster API provider manifests as a clusterctl local
repository, every download checked against a pinned sha256; the two binaries are built from the upstream
source of their release tags with `golang.org/x/net` and `golang.org/x/text` raised by a `go.mod`/`go.sum`
patch, because the Trivy gate refuses the upstream release binaries) on a hosted runner, scans it with the existing
Trivy gate and, on a `proxcloud-clusterctl-v*` tag that matches the image's version label and is on `main`,
pushes it once to `ghcr.io/mutex-solutions/proxcloud-clusterctl`. Pull requests build and scan only. No
cluster runs the image yet.

**Why:** ADR 0009's seed and workload clusters install their Cluster API providers with a clusterctl Job
inside an ArgoCD sync. Baking the provider manifests into an image built in the repository means that Job
pins one reviewed digest and makes no GitHub API call at runtime, and the image is public only through
GitHub Actions. The consumer edge (the `proxcloud-platform` chart's Job) is added with that chart.

**Views updated:** [C2c build and delivery](c2-containers.md#c2c-build-and-delivery).
## 2026-11-15: Node-group placement and egress fence for provider namespaces

**What changed:** two optional provider keys. `config.namespacePlacement` makes the
Kubernetes and database providers stamp the PodNodeSelector and PodTolerationRestriction
annotations and a `proxcloud.io/platform-role` label on their project namespaces, so the
API server keeps every new pod there on one node group. `config.database.egressFence` adds a
CiliumNetworkPolicy to a `pc-db-*` namespace: its pods reach only that namespace, kube-dns
and the API server on 6443. Both land on a namespace when it is next ensured (a project's
first attach or a new cluster or database create); nothing in the sync ensures namespaces
again, so namespaces ensured before the key was set are not changed. Without the keys nothing
changes, and nothing sets them yet: the managed-services run (ADR 0009) will, and it is off
behind its flag.

**Why:** a new control at a trust boundary. On a shared platform cluster the databases sit
next to kamaji-etcd, the kubelets, ArgoCD and a route to the PVE API, and a tenant with
PostgreSQL superuser can run commands in its database pod. Node groups only place pods;
they do not fence the network.

**Views updated:** [C2 containers](c2-containers.md) (trust boundaries: tenant database pod
to its cluster), [C3 components](c3-components.md) (Managed Kubernetes, DBaaS).
## 2026-11-15: Chart proxcloud-platform for the managed-services platform

**What changed:** a new chart, `deploy/charts/proxcloud-platform` 0.1.0, with its own tag
flow `proxcloud-platform-v*` in `helm.yml` (PR lint and render of one example per part; OCI
push to `ghcr.io/mutex-solutions/charts` from GitHub Actions only). It has two parts, chosen
per platform BOM component. `clusterctl.enabled` (`capi` on the seed, `capi-tenant` on the
workload cluster) renders `clusterctl init` as an ArgoCD Sync hook Job
(`BeforeHookCreation`) with a cluster-admin service account and the `proxcloud-clusterctl`
image pinned by digest; it refuses to render without a `@sha256:` digest. `platform.enabled`
(`platform`, workload cluster) renders the provider service account, token Secret and RBAC
of `deploy/mgmt-cluster/rbac.yaml` and `deploy/dbaas-cluster/rbac.yaml`, with the objects
both define once, plus a ClusterRole for `ciliumnetworkpolicies` (the database egress
fence), the two tenant AppProjects, a locked `default` AppProject (no source, no
destination), the MetalLB pool `services` and the tenant chart repository entry without
credentials. Nothing applies the chart yet, the tag is not cut and the image does not exist.

**Why:** the managed-services design installs the platform's own objects through ArgoCD from
pinned charts, on both provisioning paths; the installer applies the same objects with
`kubectl` today, from two files that both define the shared objects. One chart with a test that holds it equal to
those files keeps the two paths giving the provider the same rights. No running flow,
credential or network path changes; the cluster-admin Job identity exists only where the
chart is applied, which no code does yet.

**Diagrams updated:** [C2c build and delivery](c2-containers.md#c2c-build-and-delivery)
(chart element and its edge to `helm.yml`) and the
[container table](c2-containers.md#container-table) (chart row).

Files: `deploy/charts/proxcloud-platform/`, `internal/platformlife/{chart_test.go,testdata/}`,
`.github/workflows/helm.yml`, `deploy/charts/README.md`, `docs/ci-release.md`,
`CONTRIBUTING.md`, `docs/architecture/c4/c2-containers.md`.
## 2026-11-15: Platform bill of materials in the API

**What changed:** a new component of `proxcloud-api`, `internal/platformlife`, parses and
validates `deploy/platform/platform-bom.yaml`, which `deploy/embed.go` compiles into the
binary (the API image copies both). `GET /api/v1/admin/platform/bom` (`admin:service:read`,
`internal/platform/admin/platform.go`) serves it read-only with the file's sha256. No
container, external system, trust boundary or flow changes: the route reads only the
embedded file, and nothing installs from the BOM yet.

**Why:** ADR 0009 makes one BOM per release the version source of the managed-services
platform for both provisioning paths. The lifecycle job and its pages, which come later, read
it through this package, so it lands first with the rules that keep it exact (versions,
digests, `pending` and `0.0.0+` only in a `-dev` release) and tests that hold the installer's
pins equal to it.

**Views updated:** [C3e managed services](c3-components.md#c3e-managed-services-and-object-storage)
(new `platformlife` node and table row).

## 2026-11-15: Management port job triggers only with debug triggers on

**What changed:** the unauthenticated `POST /debug/<job>` triggers on the management
port (`:8081`) are mounted only when `PROXCLOUD_JOBS_DEBUG_TRIGGERS` is on. Turning the
scheduler on no longer mounts them (`debugTriggers` in `cmd/api/main.go`). The
authenticated `/api/v1/admin/job/*` endpoints on `:8080` are unchanged and are the
production way to run a job on demand.

**Why:** a trust boundary was wider than documented. The management port has no
authentication and listens on every interface; the chart keeps it off the gateway, but
any pod that can reach the API pod, or any process on a Docker host through the
container's bridge address, could charge bills, run dunning, delete projects or send
mail as soon as the scheduler was on, which every production install does.
`gen-hmac-key` was already gated on debug triggers alone for this reason.

**Views updated:** [C2 containers](c2-containers.md) (management port row).

## 2026-11-14: VM image export and publishing in one workflow run

**What changed:** a new workflow, `vm-artifact-export.yml`, takes a template in
`pc-templates` to a public VM image in one manual run. Its `export` job runs on a
self-hosted runner inside the lab: it pulls the pinned tool image by digest, guards and
copies the template read-only, runs inventory, review, sanitize and postscan in containers
without network, cold-boots two clones through the PVE API and uploads the three-file
bundle and one public evidence record. Hosted jobs of the same run publish the bundle to
GHCR, attest the digest of that push and the sha256 of the evidence record (GitHub build
provenance), check the attestation with the command the run prints and verify the image
with an anonymous pull. The publisher accepts the bundle only for the variant, OS and
Kubernetes version that were dispatched. The export job reads its lab secrets from the
environment `vm-artifact-export`, and keeps the state of a cold boot on the runner outside
the job's temp directory so the next run can finish an unclean cleanup.
`vm-artifacts.yml` became a reusable workflow that only this workflow calls;
`vm-artifact-stage.yml` and `images/vm_stage_local.py` are removed. `capsule.py` now pins
the tool image that `vm-export-tools.yml` published, instead of an image loaded by hand.

**Why:** ProxCloud is open source, so every public artifact has to be produced and
published by workflows in the repository that anyone can audit. Before this change an
operator copied, sanitized and booted the image with private scripts, filled a directory
on the runner and typed a run id and two hashes into the publisher. The publisher is
called from the export run itself, so producer and publisher are one run at one commit and
the hashes travel as job outputs; a publisher triggered by `workflow_run` would run the
default branch's code of that moment and would have to read the hashes from the upload it
checks. The export runner keeps no registry credential: it decides the image's content,
but only hosted jobs can push or sign. The digest that is attested is computed from the
manifest the publisher pushed, not read back from the tag, because a registry tag can be
moved by another writer. What the repository cannot express is who may run jobs on the
export runner: the runner group, the fork pull request approval, the protection of `main`
and the environment's branch limit are owner settings, listed in the publishing document.

**Views updated:** [C2c build and delivery](c2-containers.md#c2c-build-and-delivery).

## 2026-11-14: VM export tool image built by CI

**What changed:** a new workflow, `vm-export-tools.yml`, builds the image the VM export
containers run from (`images/vm_export/tools/Containerfile`: `qemu-img`, Python with
libguestfs, the appliance kernel) on a hosted runner, smoke-tests it without network as an
arbitrary uid, scans it with the existing Trivy gate and pushes it to
`ghcr.io/mutex-solutions/proxcloud-vm-export-tools` under one tag it never replaces. The export
pipeline is unchanged: `capsule.py` still pins the image ID it starts containers from.

**Why:** the tool image was built on a workstation and loaded onto the runner by hand.
Every public artifact, and every tool that produces one, has to come from the repository
through GitHub Actions. A reviewed follow-up change pins the published image in
`capsule.py`; until then the hand-loaded image stays, as a transitional state.

**Views updated:** [C2c build and delivery](c2-containers.md#c2c-build-and-delivery).

## 2026-11-14: One-host Docker Compose install of the portal

**What changed:** a third delivery path next to the Helm chart and the Ansible installer:
`deploy/compose` with `proxcloud-up.sh` runs Traefik, Keycloak, PostgreSQL, the API and
both consoles from the released images on one Docker host. It installs the portal only.
The Keycloak realm files are generated from the chart's templates; brute-force detection
is now on in those templates, so chart installs get it at their next upgrade.

**Why:** a first install needed either a Kubernetes cluster or the full installer. A
single host with one command is the entry path for evaluation and small sites; managed
services are added later from the portal, not by this path.

**Views updated:** [C2c build and delivery](c2-containers.md#c2c-build-and-delivery).

## 2026-11-11: Managed PostgreSQL patch and fresh catalog baseline

**What changed:** database chart 0.5.1 maps PG majors 15/16/17/18 to patch images
15.19/16.15/17.11/18.6. A newly registered DBaaS provider offers 17 and 18, defaulting
to 18. Installer name-absence/POST-only behavior and existing database chart pins
remain unchanged. Native chart renders and data-only catalog checks are required.

**Why:** security patch freshness and a PG18 offer are separate from existing
PG17 data migration. Updating a source map must not masquerade as safe major
upgrade, operator compatibility, backup/restore or deployed digest evidence.

**Views updated:** [version/catalog boundary view](../../managed-postgresql-version-baseline.md),
chart index and C4 index. No data operation, provider re-pin or publication occurs.

## 2026-11-11: Managed Kubernetes Gateway API addon

**What changed:** tenant chart 0.1.10 adds NGINX Gateway Fabric 2.8.1 and vendored
Gateway API Standard 1.6.3 carrier Secrets/ClusterResourceSet. The API/UI offer a
new explicit opt-in, not an alias for ingress-nginx. The actual cluster chart and
Kubernetes version are checked before effects. Sparse edits preserve newer picks
and raw legacy ingress values; platform bumps preserve legacy release identity.

**Why:** new clusters should use maintained Gateway API routing, while an unrelated
edit must not prune an old traffic-bearing release or silently convert its routes.
Standard CRDs are tenant prerequisites, not management-cluster CRD grants. CAAPH/CRS
converge independently; Helm wait is not cross-controller dependency ordering.

**Views updated:** [dedicated C1–C4 Gateway API view](../../managed-k8s-gateway-api.md),
managed Kubernetes runbook and C4 index. No new PVE credential, shared-cluster action,
automatic Gateway/TLS/DNS object or existing-cluster migration is introduced.

## 2026-11-11: Durable organization SSO alias retirement

**What changed:** an additive primary-only id-keyed retirement table records the
stored provider alias before Keycloak deletion. The rule snapshot checks exact
retirement before its zero-provider shortcut and excludes retired providers from
discovery/enforcement/reconciliation; fresh JIT checks the primary fence too.
Deletion retries preserve retirement through external and database cleanup errors.

**Why:** removing a broker does not revoke its already issued tokens, and an empty
provider set cannot turn a retired identity into a legitimate local/social broker.
Unknown realm-level brokers remain compatible; no token-controlled alias prefix
is treated as revocation authority. No guessed session-lifetime TTL is used.

**Views updated:** [dedicated C1–C4 lifecycle view](../../sso-alias-retirement.md),
SSO operator guidance and C4 index. All API readers must upgrade; prior deleted
aliases are not backfilled and warm-cache behavior during primary outage is not
promoted to a hard revocation SLA. No real realm, token or identity mutation.

## 2026-11-10: Tenant read, role-assignment and private-traffic boundaries

**What changed:** order reads now resolve the stored billing profile's owning
organization and require current billing-read permission before a typed response.
Organization invitations require role management for every custom role, retaining
ordinary MEMBER invitations and rejecting unknown role names. Sandbox pod lookup
now identifies actual envd serving mode from the main command and arguments, so
private native port 49983 cannot receive envd's traffic-token exemption.

**Why:** identifiers and port numbers cannot replace authority. A custom role's
permissions can change after it is assigned. Existing envd pods need compatible
classification without a new annotation, credential or workload recreation.

**Views updated:** [dedicated C1–C4 boundary view](../../tenant-authorization-boundaries.md),
this index, and the managed-sandbox/E2B traffic descriptions. No new container,
schema or external service; all held mail/lifecycle/registry features remain held.

## 2026-11-10: Legacy SMTP credential TLS enforcement

**What changed:** legacy SMTP credential AUTH now requires an actual completed,
verified TLS connection and certificate validity for the configured host before
AUTH capability selection. LOGIN independently checks TLS and the expected host,
and releases challenge responses only after an accepted Start. NoAuth retains
its existing unauthenticated-relay behavior; PLAIN preference is unchanged.

**Why:** a stripped STARTTLS advertisement must not select unguarded plaintext
LOGIN or silently proceed to an unauthenticated message envelope. Certificate
identity, rather than SNI text, preserves valid DNS and IP-SAN TLS connections.
No new transport, outbox enablement, schema, dependency or live effect is added.

**Views updated:** [dedicated C1–C4 safety view](../../smtp-credential-tls-safety.md)
and the C4 index. Production changes are confined to the existing SMTP component;
new bounded fake-peer tests do not establish live relay or release acceptance.

## 2026-11-10: Documentation reconciliation against current code (PR #176)

**What changed:** corrected current C1/C2 labels for implemented template pipelines,
split installer stages and configured shared backup integration; qualified GHCR
publication, runtime acceptance, held sandbox saved lifecycle and registry deletion.
The C4 legend now distinguishes existing code from enabled/released/accepted
behavior. Added current support/release and CI operation guides and refreshed
installer/product/developer documentation. Original ADR decisions and old C4
entries remain historical with explicit supersession notes where needed.

**Why:** old labels and runbooks still described mandatory RabbitMQ, absent
pipelines, automatic pruning or publication, and all-feature readiness that the
current code/configuration does not promise. Documentation changes do not create
a release, run a cluster operation or certify untested paths.

**Views updated:** C1 external systems, C2 current container/integration status and
C4 README semantics. No runtime architecture or capability was changed.

## 2026-11-10: Kubernetes template static build seed delivery (PR #175)

**What changed:** the existing node-template workflow gains an explicit static
network mode. A private local NoCloud `cidata` ISO supplies the live Ubuntu
installer and installed build VM network, with an explicit Packer SSH host rather
than DHCP address discovery or an inbound HTTP seed. Temporary build identity,
static configuration and seed media are sanitized before node-template tagging.
Existing DHCP mode is preserved as an explicit alternative.

**Why:** an external DHCP server is not a Kubernetes requirement, and an HTTP
seed cannot supply initial connectivity when the guest has no lease. The seed
contains temporary credentials/topology; exact object ownership, private file
permissions and verified detachment/deletion are part of the delivery boundary.
A cancelled job or failed build does not prove cleanup; no broad storage deletion
or host DHCP changes are implied.

**Views updated:** C2c build/delivery diagram, container table and trust-boundary
notes in [C2](c2-containers.md#c2c-build-and-delivery). Synthetic tests and Packer
configuration validation are not live installer/reboot/tenant-node acceptance.

## 2026-11-10: DBaaS read endpoint / replica invariant

**What changed:** replica scaling revalidates the current Application callback's
engine, offered count and explicit reader policy before mutation. An enabled
reader downscale below two returns 409 with an explicit-disable-first instruction.
The shared CREATE/SET rule retains existing 400 messages; sync projects reader
flags/host only for supported engines, exact true and a valid declared count >=2.

**Why:** a legacy one-instance reader can have no PostgreSQL RO Service or MariaDB
reader backend yet remain advertised and marked as a chargeable PostgreSQL reader
LB. Exclude that structurally impossible projection without rewriting desired
policy, chart pin or historical money. Configured feature flags are not physical
LB/readiness proof; full-spec SSA is not backend atomicity or lost-update fencing.

**Views updated:** [bounded C4/safety guide](../../dbaas-read-endpoint-invariant.md)
(component/validation/sync sequence and acceptance limits), plus C4 index. Local
fake-action/race and cached Helm rendering are not live DB engine acceptance.

## 2026-11-10: PVE single-backup deletion known-active interlock

**What changed:** the existing single `DELETE_BACKUP` path now reads current VM
config and the token-visible active restore list after its original VM/archive
ownership checks, refusing any config lock, active restore or read failure before
content DELETE. Missing/null config is refused locally; `RestoreRunning` now treats
missing/null task data as unavailable, while an explicit empty list remains idle.

**Why:** bulk deletion already refused known backup/restore activity, but the single
archive path could delete a restore's input. This is not an atomic task fence:
post-check task starts, VMID replacement, external/root writers and timeout/crash
uncertainty remain outside scope. No new lock, wrapper, schema or operation engine.
Backup/restore/retire ordering and existing task query/authorization stay intact.

**Views updated:** [bounded C4/safety guide](../../pve-backup-delete-interlock.md)
(request sequence, token visibility, shared-helper hardening and explicit limits),
plus C4 index. Hermetic wire/unit/race evidence is not real PVE/PBS acceptance.

## 2026-11-10: managed saved-runtime admission-only safety boundary

**What changed:** a static-false saved-lifecycle capability and strict low-level
current-curated-image compatibility check now refuse managed resume, paused CONNECT/
wake, fork, new pause and AutoPause/AutoResume promises before lifecycle effects.
Unfinished pause drivers and expired internal-fork automatic cleanup retain state;
capabilities/list metadata, MCP and operator/client guidance report the hold.

**Why:** old issued Apply/controller recreation and complete snapshot source/provider/
publication lineage are not excluded by CR NotFound, new head CAS, copied CREATE
annotations or dormant proof correlations. This deliberately reduces availability;
it is not full B2. No flag/test exception, lease/head protocol, schema or GC is added.
Capture/export and pinned ordinary CREATE, live access and fenced explicit discard
remain separate. Source TTL can independently expire and is never secretly rearmed.

**Views updated:** [dedicated C4/safety/compatibility guide](../../saved-runtime-admission.md),
C4 index, managed-sandbox/E2B references and client help. Tests intentionally replace
historical managed-success cases with actual admission/retention evidence, not an
unchanged restore-success claim. Local owned PG/race is not live restore acceptance.

## 2026-11-10: dormant typed snapshot registry dispatch prerequisite

**What changed:** a separate fixed `snapshot/v1` proof and empty dispatch table,
credential-free frozen source/provider/action correlations, exact full pending pin
set and role epochs, and reciprocal BUILD/IMPORT/RUNTIME/SNAPSHOT UUID exclusion.
Typed assembly observation permits managed BASE terminal release and successful
DEST publication handoff only; failed/published DESTs have no retirement shortcut.

**Why:** snapshot append is not content-preserving import. Reusing producer or
runtime receipts would skip action/source/publication obligations. Source stamps
are correlation, not current capture authority; no caller, feature flag, cluster
or registry I/O, legacy adoption, real DELETE or full-writer coverage is enabled.

**Views updated:** [dedicated C4/safety guide](../../registry-snapshot-core.md)
(context, owned PRIMARY/RC sequence, source trust boundary, role lifecycle and
conservative retention), plus C4 index. Owned loopback PostgreSQL and race proofs
are bounded core evidence, not live snapshot/resume/fork or GC acceptance.

## 2026-11-10: PR #170 typed savings contract-expired outbox (default OFF)

**What changed:** fixed fourth `savings-contract-expired/v1` family, exact validated
family_v3 CHECK, and private immutable canonical-term history. Owned PRIMARY READ
COMMITTED expiration commits status, reminder cancellation and frozen mail selection
together; all four contract mutation paths cancel pre-intent IDs even OFF/keyless.

**Why:** expiration notices must survive the decision boundary without duplicate
same-EndDate reactivation/reapproval or historical adoption. One notice per canonical
term is deliberately conservative; no lifecycle UUID, replay endpoint, financial
posting or SMTP dispatcher activation is introduced.

**Views updated:** [dedicated C4/safety/default-OFF view](../../savings-expired-outbox.md)
(context, components, transaction sequence, history and cancellation lifecycle),
and [C4 index](README.md). Original three-family payloads remain unchanged; local
bounded unit/race and owned PG17 proofs do not authorize deployment or delivery.

## 2026-11-10: typed validation approval outbox (enqueue-only)

**What changed:** new default-OFF `validation-approved/v1` family and fixed
`billing_profile_validation_approved` system template attest only the approval of
`billingProfileValidation`, not account activation. An owned PRIMARY RC transaction
locks validation then current profile, snapshots one fixed template/config and
recipients, and atomically commits status, fresh generation/history and sealed
mail. Same-generation repeats and historical APPROVED rows never re-render or
backfill. Existing pending/rejected decisions cancel unsent IDs even OFF/keyless;
sticky history prevents legacy fallback. The exact v1-to-v2 CHECK migration admits
only three version-1 families and leaves prior ciphertext/AAD/wire unchanged.

**Why:** status commit must not rely on later best-effort mail, and the old
fully-activated wording is untrue before external activation completes. Activate
stays postcommit; financial/provisioning/cloud effects are outside mail atomicity.
No production dispatcher, activation retry, delivery or inbox guarantee is added.
All readers/writers must upgrade before opt-in; older-family binary rollback onto
the v2 schema is unsupported. Producer OFF is not a schema downgrade.

**Views updated:** [dedicated C4 view](../../c4-validation-approved-outbox.md),
[safety/default-OFF guide](../../validation-approved-outbox.md), C4 index and docs
index. Local offline Go1.25 unit/race and owned PG17 proofs are bounded, not a
whole-suite, deployment, real activation or external SMTP claim.

## 2026-11-10: typed PROJECT_INVITE transactional outbox (enqueue-only)

**What changed:** default-OFF fixed `project-invite/v1` single-recipient family;
primary invite insert, one template snapshot, sealed enqueue and durable IDs now
share one owned transaction. All-match accept/decline/expiry deletion atomically
cancels persisted pre-intent rows even with producer OFF or keys absent. Schema
Ensure transactionally upgrades the original single-savings CHECK to exactly two
version-1 families, preserving existing Savings ciphertext/AAD and immutable triggers.

**Why:** a committed invitation token must not depend on a later best-effort mail
call. Rendered invitation URLs introduce a narrowly reviewed credential-bearing
AEAD body boundary, not arbitrary event/template/URL jobs. Dispatch remains OFF:
queueing is not sending, acceptance is not inbox delivery, and already-DISPATCHING
or UNKNOWN work cannot be unsent/replayed by business deletion or expiry.

**Views updated:** new project-invite-outbox.md (C3/C4 components, transaction,
credential/storage boundaries, cancellation lifecycle and availability limits),
README.md navigation and docs/mail-outbox-safety-limits.md compatibility contract.
All readers/writers must upgrade before separately authorized opt-in. Local Go1.25
race and owned PG17 evidence is finite; no deployment/SMTP activation/full-suite claim.

## 2026-11-10: fail fast on authoritative sandbox startup lifetime expiry

**What changed:** the existing Ready-clock lifetime guard distinguishes a positively
expired current provisional end or persisted UID-scoped Ready-candidate runtime end
from transient control-plane deadlines. `WaitReady` immediately returns a terminal
runtime startup error with a fixed public reason; the private expiry marker still
unwraps to `context.DeadlineExceeded` for existing callers.

**Why:** a Ready CR whose authoritative lifetime has already ended cannot become
usable. Treating its expiry as an unavailable control plane needlessly retried until
the default 120-second scheduling budget. Transport deadlines remain retryable within
the original caller/phase/total budgets; malformed/future timestamps and UID/RV CAS
checks retain their existing behavior. No TTL renewal or pending billing is granted.

**Views updated:** the startup exception in sandbox-runtime-parity.md. Local finite
Go1.25 unit/race regressions cover one-read/no-patch expiry, unchanged first-candidate
TTL, no Ready-clock pending billing, and recovery after transient network errors.
No scheduler wall-time, deployment, registry release or live-runtime claim is made.

## 2026-11-10: dormant typed runtime reference fence (bounded P2-B engine)

**What changed:** distinct RuntimeSpec/RuntimeProof/RuntimePodEvidence, one immutable
managed consumer pin, durable PRIMARY one-shot runtime marker, shared-copy local
consume/cancel and global Build/Import/Runtime UUID exclusion. Private typed guards
compose after both producer guards; only exact independently recorded pod/CR/spec
provenance binds a running consumer or releases its known terminal incarnation.
Full marker/receipt epoch CAS, monotone terminal state and nonexpiring UNKNOWN
retain uncertainty without replay, TTL cleanup or a generic release grant.

**Why:** a runtime is a long-lived image consumer, not a completed image producer.
Startup Ready must retain the image; copied receipts and CR UID reuse on resume
cannot grant dispatch or release. Desired owner retirement and exclusion of old
Apply/controller recreation remain trusted future-caller prerequisites, not a
claim that pod phase alone proves whole-product release safety.

**Views updated:** dedicated runtime reference context/container/lifecycle contract
and remaining-writer ledger in runtime-reference-fence.md. This engine is dormant:
no native/E2B caller wiring or all-writer/adoption claim, and BOTH real-delete HOLD
paths remain unchanged. Focused Go1.25 unit/race plus opt-in disposable loopback
PostgreSQL tests cover strict specs, lifecycle, kind/epoch fencing and lock ordering.

## 2026-11-09: sandbox runtime parity core from pinned EE source

**What changed:** phased bounded startup and a finite Ready-clock runtime TTL,
UID/RV durable Ready candidate/final lifetime commit, authoritative environment/ID
budgets and PID1 mode guards; independent builder resources and stable diagnostics;
operator-scoped no-build digest import worker and optional finite pull-only warming.

**Why:** slow image pulls must not consume runtime TTL or fabricate billing/usable
Ready, retry/flap must not refresh a durable lifetime origin, and source credentials
must not cross exact repository/project boundaries. Warming is current-policy,
context-bounded and runtime-capability gated, never customer-code execution/cache GC.

**Views updated:** sandbox core code invariant table and runtime adaptation contract.
Focused Go1.25 unit/race and loopback OCI tests cover the new contracts; preserve
ProxCloud's native/egress/readiness/abuse, force-OCI directory handoff, credential-free
prepare-output and durable BUILD dispatch guards. No live publication, rollout,
RBAC/labels, arbitrary registry source fallback or real-delete activation is claimed.

## 2026-11-09: registry BUILD/template participation (P2-A)

**What changed:** startup schema + BUILD-only wiring; stable owner/nonce PREPARING,
BASE+DEST pins committed before use/project TX, locked candidate revalidation and
one durable dispatch marker. Production StartBuild requires the unique opaque
proof, copied proofs share use/cancel state, and positively unused cancellation
keeps its no-remint marker. Exact pod annotations/UID evidence retain BASE aliases
until terminal; durable terminal owner checkpoints resume per-pin handoff after
pod removal. READY DEST bindings survive retained historical builds/tag edits;
trim/delete tombstones retain exact cleanup generations. Compact retired build-ID
identities survive full receipt cleanup and refuse stale pre-prepare resurrection.
All public readiness projections/usable selections wait for completed handoff;
current retained From/Image refs conservatively HOLD parent cleanup, without
claiming complete durable provenance pin coverage. Independent retired generations
continue cleanup before aggregated HOLDs return, so an eligible retired child
cannot starve its held parent forever; same-digest ambiguity remains conservative.

**Why:** retrying an ambiguous apply or independently minting in-memory proofs
could dispatch twice; stale saves/error handlers could lose completed tags or
poison a known owner. Full owner CAS and resumable exact terminal transitions keep
uncertainty visible without a lease, guessed success or SQL transaction around
new network effects. Other writers/adoption are not covered; BOTH real-delete
paths stay unconditional HOLD.

**Diagrams updated:** BUILD participation code invariant table and tracked operator
contract. Focused unit/race + real-PG/fake-K8s/loopback-S3 cover admission/one apply,
known refusal vs UNKNOWN, proof copy/cancel/no remint, generation cleanup and owned
BASE+DEST crash checkpoints before/after each handoff with no old pod. No live
registry/Kubernetes actions or real-GC acceptance are claimed.

## 2026-11-09: dormant durable registry pins and real-delete HOLD (PR1)

**What changed:** add an explicit PRIMARY DB-only pin/prune-intent core, canonical
trusted-host/current-project scope checks, independent-commit inherited-TX refusal,
READ COMMITTED namespace-first admission, full owner/generation/epoch receipts,
observed binding generation cleanup and nonexpiring UNKNOWN/SENDING holds. Both
scheduled/debug and project-teardown real manifest deletion return typed operator
HOLD; off/dry-run remain unchanged. No startup schema call, writer integration,
worker, lease, coverage flag, HTTP effect or new dependency is introduced.

**Why:** finite scans cannot fence a new reference after their last observation;
lease/epoch changes cannot stop an old registry HTTP DELETE. Missing receipts must
not auto-expire, resend or silently report completed project cleanup. Preserve
requested alias identities so different aliases may bind the same digest safely.

**Diagrams updated:** C4 code component/invariant table plus the bounded operator
contract. Focused race/unit and six local real-PG tests cover both admission orders,
RR snapshot defaults, same-UID stale-generation cleanup, alias convergence,
UNKNOWN age/no-replay, project scope/inherited transactions and ON/HTTP0 holds.
Writer participation + full legacy adoption (PR2), then separately approved exact
scoped GC (PR3), remain prerequisites; no real-delete acceptance is claimed.

## 2026-11-09: bounded volume headroom and snapshot retype guards

**What changed:** EXTEND takes required provider headroom and verifies current
nonpending live disk size and same-token node/storage capacity before its existing
R1 intent. Reserve the exact growth bytes, not the full target. Missing/null,
negative, over-total or overflowing metrics and unknown disk sizes refuse409.
SERVER RESIZE root growth joins that guarded path before shutdown/flavor writes;
growth/backend failures are no longer swallowed. RETYPE checks an authoritative
snapshot list before `MarkMoving` and repeats inside the service holder session:
ignore `current`, conservatively refuse any real VM snapshot or unknown inventory.

**Why:** cache quota size is not capacity evidence, thin/shared storage still
needs the configured safety margin, and a PVE snapshot prevents delete=1 moves.
A predictable refusal must not leave a moving mark, stop a VM or create a mutation
intent. No automatic snapshot deletion, root credential fallback, tenant headroom
override, lease-engine changes or claim of atomicity against external operators.

**Diagrams updated:** C4 guarded volume sequence/invariant table and operator UX
repair guidance. Existing create/rebuild/full-copy placement and heavy move
budgets are unchanged. Focused local fake-wire and real PostgreSQL row-follow
regressions; deployment and owned-fixture acceptance are separate normal gates.

## 2026-11-09: atomic savings reminder decisions (enqueue-only PR B)

**What changed:** an explicit default-false reminder producer flag couples the
current ACTIVE/expiry-generation/tightest-window decision, one rendered template
snapshot, strict encrypted outbox enqueue and queued/skipped bookkeeping in one
PRIMARY transaction. Schedule identity is contract + canonical expiry, not random
reminder ID; recipient metadata uses per-event ordinals, not email hashes. Local
client/admin cancel/extend/expiry/delete joins contract -> reminder -> outbox locks
and cancels only pre-intent work. A keyless cancellation capability stays wired
when the producer is OFF; any durable history prevents legacy SMTP fallback.
Admin no-op/render-only edits preserve future windows and immutable selected mail.
Batch candidates are identity hints only: the candidate row is reread under the
contract/reminder locks before legacy adoption, so an expiry mutation cannot turn
a stale snapshot into an empty DONE schedule that poisons the next generation.
Creation rejects empty window sets; a deterministic PG regression proves both
client/admin expiry changes still permit the new generation's later due enqueue.

**Why:** SMTP-before-SentAt and save-before-notify had crash gaps; ignored errors
could mark missing messages as sent. A producer rollback, existing admin raw edit
or competing scheduler must not reopen or strand an old notification generation.
Queued/suppressed/blocked/no-recipient are not delivery evidence; legacy processed
SentAt remains no-resend evidence, with conservative migration for ambiguous history.

**Diagrams updated:** C4 decision+enqueue sequence and contract invariants; safety
limits document the producer flag, mandatory key, migration/OFF behavior and typed
counts. SMTP dispatcher remains OFF, other notification families best-effort,
no resend/backfill/real-recipient rollout or timed billing changes. Targeted real
PostgreSQL tests cover two schedulers/processors, atomic rollback, keyless OFF
cancellation, admin edits/no-op/delete, legacy evidence and canceled claim fences.

## 2026-11-09: dormant durable reminder mail infrastructure (PR A)

**What changed:** dedicated primary `mail_outbox`/event fingerprint/append-only attempt tables;
owned-business-transaction enqueue of one frozen recipient envelope per row, additive strict
key-ID AEAD blobs, typed bounded SMTP and opaque RBAC read-only status. T2 intent commits before
connect, no SQL transaction surrounds SMTP, expired intents remain UNKNOWN, and late definitive
receipts bind only to the same immutable attempt. Dispatch is OFF: no worker registration,
business producer, cron, backfill, production enable flag or resend API. Legacy mail/textcrypt
behavior, broker/Compose/chart configuration and all notification callers are unchanged.

**Why:** a database-only durable-job completion cannot atomically ACK SMTP, and a lease cannot
kill an old SMTP socket. Lost EOD receipts must not silently resend; random ciphertext cannot
serve immutable deduplication. Per-recipient sealed snapshots, keyed plaintext fingerprints and
explicit UNKNOWN holds make the uncertainty and privacy boundaries reviewable before PR B's
atomic savings-reminder decision is added.

**Diagrams updated:** C4 mail-intent sequence/invariant table. [Safety and limits](../../mail-outbox-safety-limits.md)
document the dormant scope, 20-recipient/1-MiB/8-attempt/30-day bounds, mandatory TLS/key behavior
and local PostgreSQL + loopback transcript evidence. No actual SMTP recipients or lab changes.

## 2026-11-09: broker-free deployment of PostgreSQL durable jobs

**What changed:** fresh Compose, Helm quickstart/defaults and installer stage 40 need no RabbitMQ
container, CR, operator, API credential or readiness dependency. The API always runs bounded
primary-DB workers; scheduler/debug default false controls new timed work/routes, not an existing
queue pause. Concurrency/poll/lease are wired explicitly. Optional reader DSNs live in Secrets;
CNPG `-ro` is generated only with explicit status-reader opt-in and replicas, while queue/finance
remain on writable `-rw`. Old API Secrets may omit the optional reader key. External billing HTTP
behavior is unchanged; this first slice is engine/native billing, **not durable mail**.

**Why:** PostgreSQL is already authoritative for billing; durable, fenced work should not depend
on another broker/operator or disappear with an API process. Removing desired resources must not
remove historical data: existing upgrades require explicit stopped-producer/consumer and
queue-drain/reconciliation/snapshot evidence. Helm removal needs a prior stored keep-manifest
transition, Argo pruning needs live Prune/Delete=false protection before applying new state;
stage 40 only reads and asserts, never patches/deletes a broker/PVC/operator. Compose preserves
the old service/image and anonymous volume identity behind an explicit legacy profile; operators
replace only the API, not down/remove/recreate data. A legacy profile/timeUnit message has no
original cutoff, so automatic current-cycle replay is forbidden by the operator runbook.

**Diagrams updated:** README overview, architecture boot/container views, C2 management workers/reader,
C3 billing/platform and C4 rating path. [Cutover runbook](../../postgres-jobs-migration.md).
Validation is local rendering/lint and mocked installer migration gates; no existing lab resource
or deployment is changed by this PR.

## 2026-11-09: primary durable native billing and transactional enqueue

**What changed:** the API no longer connects to RabbitMQ. Native dispatch enqueues a versioned original profile/cadence/cutoff on PRIMARY; bounded competing workers use SKIP LOCKED, DB-clock UUID-owner/epoch leases and fenced retry/ACK. The DB-only worker joins all service bill mutations, a retained financial receipt and ACK in one pgdoc transaction; `EnqueueTx` joins the same business commit and rejects wrong-database contexts at every Store boundary. Monthly clock and deletion accrual honor original cutoffs; watermarks never rewind. Issued cycles require reconciliation, and invoice issuance defers on known unresolved backlog. Status is bounded/lag-tolerant with an optional separate read-only pool; authorization/replay/claims/finance never use it. Replay preserves immutable payload and commits operator audit. Legacy fanout true is a migration error, not a silently dropped queue.

**Why:** a delayed Rabbit payload had no original cutoff, poison was dropped and business commit versus broker ACK was not atomic. A read replica cannot coordinate leases/receipts or fresh security decisions. Stock compatible River completion/rescue paths did not fence a superseded attempt; a compact fixed-kind primary module avoids a generic framework/fork. At-least-once execution plus financial receipt is not external exactly-once behavior.

**Diagrams updated:** C4 durable job sequence and invariant table. Deployment C2/C3 removal/configuration is a separate PR after legacy drain/reconciliation; mail/invite outbox and cross-pod SSE are explicitly not claimed. Real PostgreSQL tests cover ownership/crash/transaction boundaries and actual bill money/units; operator migration/retention evidence is in `docs/durable-jobs.md`.

## 2026-11-09: poll the actual worker of a cross-node seed upload

**What changed:** ISO uploads require a nonempty, structurally valid `imgcopy` UPID, but no longer require its
worker node to equal the requested storage node. The authenticated UPID selects the node polled by `WaitTask`;
configuration and content-delete endpoints retain their target-node checks. Null/missing/malformed task identities
remain unknown mutations behind the existing durable fence.

**Why:** PVE's upload handler runs on the API-entry node and copies to a different target via scp. The live seed
migration/rebuild drill targeted pve2 through pve1 and received a completed pve1 imgcopy task; treating that valid
identity as unknown unnecessarily stopped rebuild after replacing its boot disk. The regression asserts upload-to-
pve2, poll-running/OK-on-pve1, then config-attach-on-pve2 in order, without weakening uncertainty or cleanup guards.

**Diagrams updated:** none; the existing PVE client/seed component boundary is unchanged. No lab writes in this fix.

## 2026-11-09: usable small static IPv4 subnet pools

**What changed:** `VnetStaticPoolFor` uses a dedicated `staticHostRange`, independent of PVE DHCP sizing.
Static `/29` and `/30` subnets use usable host addresses; `/28` and larger keep the network+10 reservation.
Whole-address IPv4 arithmetic bounds the span to its subnet, with network/broadcast and gateway endpoints
removed. The allocator continues skipping an interior gateway, exclusions and allocated addresses. Unsupported
or malformed static subnets return an error, not empty range endpoints. DHCP keeps its existing `/28` minimum;
the network-create API still accepts `/29` or larger.

**Why:** a valid network-created `/29` reused the DHCP helper's minimum-size guard and returned an empty span,
so the subsequent server allocation received `Ranges:["-"]` and failed with an invalid-pool 503. Small static
subnets need usable hosts, not relaxed DHCP constraints or a new API rejection of existing valid networks.

**Diagrams updated:** none; C4.1 symbol table and address-allocation contract describe this internal fix.
PVE helper tests and fake-PVE/project allocator regressions cover `/29` exhaustion, `/30`, an upper `/25`,
gateway placement, DHCP sizing and malformed/IPv6/out-of-subnet pools. No lab resources were changed.

## 2026-11-09: ordinary server seed artifact ownership and guarded cleanup

**What changed:** every new ordinary server ISO receives a write-ahead artifact row with immutable installation identity
and a 128-bit random exact filename. Superseded/failed files survive independently of encrypted active seed rows.
All erase/empty paths share one fail-closed gate, cooperative replica lock and non-expiring durable operation claim
that survives session-lock connection loss. Product backup/restore pins all provider artifacts before dispatch until
operator archive/task reconciliation; this intentionally favors retention over unsafe archive-reference inference. Optional operator-provisioned global
GET-only credentials prove full ACL visibility (including exact NoAccess shadows), then scan every current/pending/
snapshot/template config. Same random basename on any storage vetoes alias references; identity drift and unknown async
mutations retain files. Two no-reference observations and 24-hour grace precede cleanup. Admin secret-free status and
Test connection warning expose pending risk. Legacy files are report/operator-owned, never prefix-adopted.

**Why:** local cache absence is not proof of global non-use, and PVE upload/delete do not check references. Upload before
active-row persistence and log-only replacement cleanup lost recovery authority. Preservation takes priority over eager
erase: no reader means pending warning, not blanking a live static-network CD or dropping its encrypted rebuild source.
No new portal grant, boot scrub, guest agent execution, URL/static-network change or lab mutation. Independent privileged
external writes still need coordination; this is not an atomic PVE compare-and-delete guarantee.

**Diagrams updated:** C3 IaaS seed journal/read-only reference gate components and edges. Operator details and deferred
live confidentiality acceptance: [server-seed-safety.md](../../server-seed-safety.md).
## 2026-11-09: DNS ownership before tenant zone creation

**What changed:** new project/provider/canonical-zone challenges return a256-bit TXT value once and retain only a scoped
SHA-256 hash. Pending30min and verified10min lifetimes, single-use durable consumption, project-wide10live/20hour
challenge quota and10s verification backoff bound the lifecycle without reserving domains. Native cloud and MCP create
share the mandatory gate. Strict IDNA+PSL validation and actual exact-owner TXT queries over bounded TCP to fixed public
recursors (or explicit operator-only literal-IP overrides) happen before creation; CNAME/DNAME indirection and resolver
failures refuse. Project/provider/permission/config-binding checks and live PowerDNS overlap checks remain at creation.
A global DB advisory lock serializes actual creates across provider aliases; creates have a10s total deadline and a
durable60s per-project attempt cooldown across proofs/providers, so a slow-backend retry cannot continuously monopolize
the shared namespace. Verification is per-project/nonblocking and
row-lock transitions cannot overwrite a consumed/cancelled proof. Consumption commits before upstream I/O, so uncertain
failure cannot replay. Tokens/hashes stay out of lifecycle audit; proof TXT mutations redact values. UI guides publish →
verify → create → delegate, with clear cache/expiry/retry instructions. MCP exposes the same lifecycle, never a shortcut.

**Why:** suffix/overlap checks alone allowed any tenant to squat an unowned domain and exclude its ancestors/descendants.
A pending challenge must not become a new domain-lock denial of service, and creating a zone first would let the platform
vouch for its own unproved tenant data. Fixed resolver trust avoids the host's split authoritative view and tenant SSRF;
this is conventional TXT control proof, not DNSSEC/legal ownership. Private lab overrides explicitly prove only controlled
drill data. Existing legacy zones are not removed or retroactively gated; upgrade every API replica before reopening creates.

**Diagrams updated:** C1 external resolver trust, C3 DNS ownership components and C4 sequence/invariants. Operator API,
upgrade, cache and lab-override details are in cloud-integration.md; customer/MCP docs describe the required flow. HTTP/
Postgres tests use real TCP DNS and fake PowerDNS, with no public DNS grant or claim of a production-delegation drill.

## 2026-11-09: functional native automatic pause and recovery

**What changed:** native pods mount the existing read-only node runtime and run a PID1-only `-native` mode that marks
boot then execs the original argv, retaining image USER/env/workdir/signals/exit behavior. Native automatic pause now
uses the working filesystem snapshot path; a project-scoped native paused list/resume/delete API recovers it without
turning envd on. Resume reuses suspension/release/quota/rotation/billing and pause claim locks. Automatic pauses persist
a credential-free policy/connection-fingerprint/sample guard and reauthorize deletion under the capture lock after
asynchronous image assembly/redrive. A changed policy, UID, activity or stale telemetry retains the original; an
unknown/absent/replaced source never causes the only usable snapshot to be discarded. Guards bind the host-owned main
container ID/restart count as well as CR/pod UID: a same-pod restart can lose the writable filesystem. Cancellation,
abandonment and stale-pause/resume adoption require positive original-filesystem identity; replacement conflicts return
409 with the copy retained for recovery after operator removal of the replacement. Actual pod and desired CR must both use
the native helper. Unsupported envd + pause/kill (including disabled provider edits) and pause without storage are
rejected explicitly in API/operator form; SDK remains alert-only.

**Why:** the prior native opt-in could never pause shipped pods (no mounted helper or boot marker), and only exposing
E2B resume stranded native snapshots. Proxy request counting is insufficient proof for detached/silent SDK processes,
HA gaps or direct bypass; this bounded native capability adds no credentials/RBAC or tenant process trust. Native
images require writable `/tmp`; upgrade node runtime before portal and recreate legacy native pods. Handler/Postgres
regressions hold assembly, prove source remains until image usable, recover files through native resume, and cover late
policy/activity/UID/stale metrics, failed capture, suspended/foreign access and expired source.

**Diagrams updated:** C3 managed-service runtime node and safety component contract. Live lab verification is a separate
post-merge gate, not claimed by the simulated cluster/image fixture.

## 2026-11-09: show the effective egress cap before sandbox creation

**What changed:** the sandbox create dialog's limits include the selected curated
template's egress cap, falling back to the provider's default before selection.
**Why:** the API and running rows already exposed the cap, but a customer could not
see that constraint before starting a sandbox. This is display-only; the host CNI
remains the enforcement boundary. **Diagrams updated:** none; C3 sandbox component
text records the client-facing limits contract and the measured SB10 status.

## 2026-11-09: nginx public asset modes independent of umask

**What changed:** both SPA images normalize only nginx's public document root to
0755 directories and 0644 files; the entrypoint sets its generated `config.js` to
0644 before starting nginx. The Docker regression checks both images and HTTP
responses under umask 077, with an existing 0600 config and a missing config.
**Why:** Vite preserves public-file modes from a restrictive checkout, and shell
redirection preserves an existing 0600 mode; nginx workers then return 403 for the
runtime config and brand SVGs, making the SPA fall back to development auth URLs.
No secret paths or global umask are changed. **Diagrams updated:** none; C2 build
and delivery text records the existing SPA containers' public-file contract.

## 2026-11-09: sandbox abuse controls and wait-only worker replacement (SB10)

**What changed**

- Provider and curated-template egress caps (100 Mbps default), Cilium bandwidth manager and per-pod annotation,
  plus a host-owned chained CNI TBF on real pod `eth0` before customer code starts. Cilium uses `customConf`;
  hostNetwork node-setup owns the chain and atomically installs the static guard from the runtime image.
- A hostNetwork unprivileged collector reads its own kubelet `stats/summary` using a separate `nodes/stats` GET
  identity and pinned public serving chain. Dedicated namespace ConfigMaps contain only CPU/network counters,
  pod UID and node identity. The portal reads those, never obtains `nodes/proxy`.
- Review hardening: CNI binds live pod UID/node to kubelet CNI arguments; installation and release gate require deployed
  Cilium customConf/no writer, and stage55 awaits it then rolls all old writers before installing the chain. Final action
  freshness validates collector/CPU/network timestamps independently; rotation scope fingerprints its encrypted connection.
  Capture/exec advisory locks use a separate bounded connection pool, so lock holders/waiters cannot exhaust the primary
  store pool needed for independent snapshot progress transactions (MaxConns=1 regression).
- Review safety: envd/E2B providers alert only; automatic pause/kill is refused because a silent SDK streaming exec
  has no trustworthy inactivity marker. Native exec serializes with the capture/action lock. Destructive actions recheck
  exact fresh policy/attachment/connection and node activity under that lock; handler/Postgres regressions cover stale
  disabled policy, reused pod, renewed exec/traffic, alert and opt-in kill, and unsupported pause.
- Minutely sustained-CPU/inactivity sampling persists consecutive windows in `sandbox_safety`; detections and
  action outcomes are audit events. Default alert, operator mail template and admin filter/project count; provider
  explicit pause/kill opt-in. Actions revalidate CR/pod UID and provider/project ownership and skip busy captures.
- Default-off wait-only worker rotation: explicit namespace/cluster/MD allowlist, NodeRestriction-protected worker
  labels and CAPI nodeRef UID, empty preflight, cordon/recheck, durable provider start fence and beta2 `rollout.after`.
  Creates, resumes, builds and snapshot assembly serialize with the fence; replacement must converge before reopening.
  No eviction, drain, force delete or automatic pause. Read-only admin plan and mgmt-only job triggers.
- Installer upgrade now reapplies stage 55 cluster as well as fresh installs. The worker Ready wait follows
  hostNetwork node-setup/CNI installation, preventing fresh-install deadlock when Cilium customConf disables its own chain writer. Admin settings, client effective cap,
  SDK-visible limits and operator runbook updated.

**Why**

- Cilium native-device EDT does not limit same-node traffic: capability spike measured about 130 Mbps despite a
  1 Mbps annotation. TCX bypasses host-veth classic police. Host-configured real pod netns TBF works independently
  of TCX; it also avoids a reconciliation startup gap. Node metrics are required because tenant `/proc` is untrusted.
- A heuristic can match legitimate unattended compute: default alerts preserve data. Missing/stale samples, gaps,
  activity or identity/counter changes reset evidence. Rotation must never destroy a live sandbox or sole snapshot copy.

**Diagrams updated:** C3 managed-service components and SB10 safety edges.

## 2026-11-08: a fork retried after 503 reuses the snapshot still being assembled

**What changed**

- E2B fork (`internal/platform/project/e2b_snapshots.go`): a fork whose snapshot is not ready within 60 s keeps it
  (template field `forkUntil`, 5 minutes from the request) and answers 503. A fork of the same sandbox in the same
  project before then takes that snapshot instead of capturing again, waits up to 60 s for it, and forks from it once
  the image is ready; the snapshot then goes. A failed assembly still drops it. Job `sandboxBuildSync` drops a fork
  snapshot past its window that no retry took (also after an API restart).
- `tests/e2b-compat/pause.py`: fork and create from a snapshot are retried on `ServiceBusyException` (5 tries with
  backoff); autoPause is drilled without autoResume (the SDK refuses it with `mode: "filesystem"`), and the
  autoResume wake separately, with `on_timeout: "pause"` and no mode.

**Why**

- The strict lab drill (stock SDK 2.63, main 5df7f4e) on a site where a snapshot image takes about 66 s to assemble:
  fork answered 503 after 60 s, as designed, but every retry took a new snapshot that again needed 66 s, so a fork
  could never succeed there. A create from a named snapshot already converged (a retry takes no new snapshot).

**Diagrams updated:** none; no container or component changed.

## 2026-11-08: sandbox pause answers before its image is ready; isolation lets workers reach their VM firewall endpoints

**What changed**

- E2B pause (`internal/platform/project/e2b_snapshots.go`): answers 204 once the capture is in the bucket, with the
  paused record in state `pausing`; the sandbox keeps running and billing, held past its own end if needed, until a
  background step sees the image pushed, then it is deleted (`stopping`, then paused). A failed assembly drops the
  pause and gives the sandbox its own end back. A connect, resume or wake during `pausing` waits up to 45 s, then
  cancels the pause and answers with the running sandbox. Fork and create from a snapshot wait at most 60 s from the
  request for the snapshot, then answer 503. A list shows a pausing sandbox once, as paused.
- `sandbox.Service.ShutdownAt` sets a sandbox's cluster deadline outside the timeout limits (the pause's hold).
- Cluster isolation (`internal/cloud/pve/network.go`, C4.1 rule 6): a TCP `ACCEPT` from `sandboxCidrs` to each
  `address:port` the workers' VM firewall opens (registry, build bucket, portal), above the sandbox `DROP`s; the
  isolation gate checks them as part of the exact set. Build and snapshot pods give up a connect after 10 s.
- `tests/e2b-compat/pause.py`: the strict pause, resume, fork and snapshot drill with the stock SDK.
- Review fixes: a pause records its sandbox only if it still exists and is not being deleted, and a kill of a running
  sandbox takes the pause lock (a kill during the capture no longer comes back as paused with a billed snapshot). The
  `pausing`/`stopping` lease is 2 minutes, renewed by the pause's background step; job `sandboxAutoPause` takes over
  one whose lease lapsed (API restart) and finishes it. A resume that drops a stale pause gives the sandbox the
  timeout asked for. A failed pause leaves the sandbox at least 5 minutes. A sandbox endpoint in the tenant pool or a
  blocked range is not opened.
- Re-drive fix: the pause's driver follows the image until it is pushed or its build fails, with no deadline from the
  pause's start (a re-drive past 15 minutes read the build with an expired context, took it as gone and dropped a
  ready snapshot, losing the files of a sandbox the cluster had removed at the hold). A failed store or cluster read
  is retried, not taken as a gone snapshot; a failed delete of the original gives the pause up only if the original
  still exists. The native cloud-resource delete of a sandbox ends a pause under way and deletes under the pause lock,
  like the E2B kill (it could otherwise be finished as paused).

**Why**

- The stock E2B SDK cuts every REST call at 120 s (60 s `request_timeout`, applied by pyqwest as read plus write).
  Pause, fork and create from a snapshot waited for the image inside the request and were cut at exactly 120 s on the
  lab, so the client lost a pause that went on, or a fork it could not see.
- The lab's build bucket sits on a management network. The isolation's sandbox `DROP` (before the exit node's SNAT)
  dropped the workers' traffic to it although their VM firewall opened it, so no snapshot or template build could
  fetch its input: each connect took 127 s to time out, four attempts per pod.

**Diagrams updated:** none; no container or component changed (C4.1 rule text in c4-code.md updated).

## 2026-11-08: sandbox-init runs the init only as PID 1 without arguments

**What changed**

- `cmd/sandbox-init`: an exec with an argument it does not know, or with no argument from a process that is not
  PID 1, now exits 2 with the reason. Before, both ran a second init inside the running sandbox.

**Why**

- Found in the SB7 lab drill: the portal asked a node with an older runtime for `sandbox-init -snapshot` (pause).
  The old binary did not know the flag and started a second init, which removed the ready marker and looped on
  envd's port; the pause failed after 126 s as it should, but the sandbox stayed unready (503 from the proxy) until it
  was killed. The same happens to any future mode on a node node-setup has not rolled yet.

**Diagrams updated:** none; no container or component changed.
## 2026-11-08: C2 caught up with the code: token-authenticated surfaces and the delivery pipeline

**What changed** (documentation only; no code or behaviour change)

- C2 API surfaces: rows for `/e2b/**` (a project's `e2b_` sandbox API key), `/api/v1/internal/sandboxes/**` (the
  sandbox provider's `proxyWakeToken`), `/api/v1/nocloud/**` (per-VM seed token) and `/api/v1/console/**` (console
  token). The debug-trigger row says `gen-hmac-key` needs debug triggers, not just the scheduler.
- C2 trust boundaries: the same three credentials as rows.
- C2c build and delivery: `docker.yml` also builds sandbox-proxy and sandbox-runtime; `sandbox-templates.yml` and the
  `proxmox-kamaji-cluster` chart are drawn; the K8s node template pipeline is Implemented (`k8s-node-templates.yml`),
  as the container table already said. The container table gains the kamaji chart row and the full workflow list.
- C4 code: the billing registry row lists every provider `cmd/api/main.go` registers (image, share, sandbox, sandbox
  snapshot were missing).

**Why**

The C4 maintenance rule wants every trust boundary in C2. Four public-prefix surfaces that authenticate with their own
token were only in `pkg/auth`, and the delivery diagram still showed the K8s node template pipeline as Planned while
the table and the workflow said otherwise.

**Diagrams updated:** C2 (API surfaces, C2c, container table, trust boundaries), C4 (billing registry row).

## 2026-11-08: MCP tool audit: dispatch skips the azp binding, 30 new tools, route test

**What changed**

- MCP tool calls run on a context marked by `auth.WithMCPDispatch`; `verifyJWT` skips the `azp` binding for it, as it
  already did on `/mcp`. The admin console's `azp` check (`adminContext`) and the Admin API gate are unchanged.
- Client toolset: `list_project_services`, `list_public_images`, `create_server`, backups (`list_backups`,
  `create_backup`, `restore_server_backup`, `delete_server_backup`), snapshots (list, create, rollback, delete),
  `enable/disable_server_protection`, Kubernetes (list, create, `get_kubeconfig`, `set_kubernetes_node_groups`,
  `upgrade_kubernetes_cluster`), databases (list, create), DNS (zones, records list/set/delete),
  `list_sandbox_templates`, `get_sandbox_access`. Admin toolset: `test_proxmox_connection`, `test_object_store`,
  `get_sandbox_release_gates`, `list_billing_profile_suspensions`.
- A tool row can fix a param's value (`param.fixed`, left out of the input schema) and force `destructiveHint`
  (`toolDef.destructive`); `test_` tools are annotated read-only.
- `TestMCPToolRoutesExist` (`internal/server`) matches every tool's method and path against the app router.
- A param can list its allowed values (`param.enum`: schema `enum`, refused at dispatch otherwise); `server_action`
  takes only REBOOT, HARDREBOOT, START and STOP.
- The sandbox create's autoPause and autoResume checks (autoResume needs autoPause; autoPause needs snapshot storage;
  autoResume needs the provider's wake token) moved from the E2B create to `pauseRefusal`, which
  `createSandboxResource` runs for both creates, so the console and `create_sandbox` get them too.

**Why**

- `/mcp` accepts a token from any client of a known issuer (an MCP client registers its own), then every tool re-sent
  that token to `/api/v1`, where the `azp` binding refused it: OAuth sign-in passed the gate and failed on every call.
  Skipping the binding only for the token `/mcp` already accepted adds no new way in; operator tokens still need the
  admin client, so operators use an API key, as the docs now say.
- An action tool whose action string the agent typed could be told to run another action than its name and its
  annotation say; a fixed value cannot.
- No test tied the tool rows to the router, so a renamed route would only have shown when an agent called it.
- `server_action` is annotated non-destructive but its route also runs DELETE_BACKUP, ROLLBACK_SNAPSHOT and
  RESTORE_BACKUP, which have their own destructive tools; free text let an agent reach them under the wrong hint.
- `create_sandbox` advertises autoPause and autoResume through the native create, which skipped the E2B create's
  checks: an autoPause sandbox where pause is off would be deleted at its timeout with its files, and an autoResume
  one with no wake token would never wake.

Diagrams: none changed (no new container or component).

## 2026-11-08: Quick start guide

**What changed**

- New `docs/quickstart.md`: a use-case table (laptop with Docker Compose, one Proxmox node, production `allinone`,
  `split` with managed Kubernetes, databases and sandboxes, the Helm chart alone), and per path the components it
  deploys, the inventory keys to fill, the command, the first login and the first steps after install. Also the
  Standard and Full storage tiers, the add-ons (GPU, PowerDNS, load balancers, backups, per-organization SSO,
  payments), what each installer stage installs and which key switches it, and the common first-install failures.
- The README's Quickstart section now points at it with a short path table.
- The Helm path (E) uses the chart's `values-quickstart.yaml` (PR #127) for a cluster without operators and keeps
  the operator install as the production path; it also says how to build and load the images until a release is
  published.

**Why**

- A new operator had to read `docs/install.md` end to end, plus `defaults.yml`, to learn which keys a single node or
  a split site needs. The Helm instructions also missed the `helm repo add` lines `helm dependency build` needs on a
  clean machine.

**Diagrams updated:** none; no container or component changed.

## 2026-11-08: PR #127 Helm quickstart install and first-run seed Job

**What changed**

- Chart `proxcloud` 0.3.29: `values-quickstart.yaml` installs api, ui, admin, PostgreSQL and RabbitMQ (bitnami
  subcharts) and Keycloak with its realms on a cluster with no operators, reached by port-forward on fixed localhost
  ports; secrets come from `--set` flags only.
- New hook Job `seed` (post-install, post-upgrade; PostSync under ArgoCD): the api image runs psql with the api's own
  DSN and writes `seed.platformConfiguration` and `seed.billingConfiguration` into `platformConfiguration` and
  `billingConfiguration` only while those tables are empty, under the same advisory lock `internal/pgdoc` takes to
  create a table.
- `keycloakConfigCli.adminPassword` is rendered into the Secret `<fullname>-keycloak-admin`; the quickstart's Keycloak
  takes its bootstrap admin password from it.
- New values `api.defaultRegion`, `api.billing.timeout`, `api.mail.businessName` (env the API already read).
- The chart README lists the two `helm repo add` lines `helm dependency build` needs, and how to build and load the
  api/web/admin images when the chart's `appVersion` is not published on ghcr.io yet.

**Why**

- A Helm install needed both operators in place, a realm made by hand and the seed run by hand before billing worked;
  the owner asked for a one-command Helm install beside `docker compose up`.
- The seed writes into empty tables only, so the operator console and `deploy/seed/seed-operator.py` stay the owners of
  those documents and no upgrade rewrites them.

**Diagrams updated:** c2-containers.md (PostgreSQL row)

## 2026-11-08: Sandbox pause, resume, snapshots and fork of the filesystem; autoPause and autoResume (SB7)

**What changed**

- E2B `pause`, `resume`, `snapshots` (create, list), `fork`, `connect` of a paused sandbox, `state=paused`, and the
  create's `autoPause` and `autoResume`, ported from the earlier implementation
  (`internal/platform/project/e2b_snapshots.go`). Filesystem only: `memory: true` and `autoPauseMemory: true` answer
  400.
- New component, pause and snapshots: `sandbox-init -snapshot` (`cmd/sandbox-init/snapshot.go`) writes a gzip tar of
  what changed since boot; the portal uploads it to the template build bucket and reads it as a whole archive while it
  uploads; a pod in `sbx-build` `crane append`s it onto the sandbox's image and pushes it with the project's build
  account. A snapshot is a `kind: snapshot` record in `sandbox_templates`; a paused sandbox is its saved CR in the new
  table `sandbox_paused`, every transition under a per-id transaction lock and a lease.
- Resume and fork count against the provider's limits and the project quota like a create
  (`Service.ResumeSandbox(..., quota)`).
- Job `sandboxAutoPause` (every minute) and debug trigger `run-sandbox-autopause`.
- The wake endpoint resumes autoResume sandboxes: the bearer must be the paused sandbox's own provider's wake token, and
  the client's envd or traffic token the sandbox's own; a suspended project or profile answers 403. Stage 56 sets
  `PROXCLOUD_WAKE_URL` (`sandbox.proxy.wake_url`) and rolls the proxy on a change; stage 60 writes
  `config.sandbox.portal` (`sandbox.proxy.wake_address`), and the workers' VM firewall admits that address and port
  (`SandboxFirewall.PortalAddress`).
- Billing: a stored snapshot is a `SANDBOX_SNAPSHOT` row per GB-hour from ready to resume, kill, template delete or
  teardown. Teardown archives those rows and forgets paused sandboxes; the registry prune keeps the images paused
  sandboxes ran.
- Build and snapshot pods request 2 GiB of ephemeral storage under the 30 GiB limit; Zot accepts Docker manifests
  (`compat: [docker2s2]`).

**Why**

- E2B users pause sandboxes to stop paying for compute and come back to their files; until SB7 an autoPause sandbox
  had to be refused, since it would have been deleted at its timeout.
- gVisor in a pod has no memory snapshot. Serving a memory pause as a filesystem pause would drop processes the caller
  asked to keep, so it is refused.
- The earlier attempt's lab drill had a 191 MB capture that crane could not read; that pause had already deleted the
  sandbox, which was lost. The archive is now checked while it uploads, and a pause deletes the sandbox only once its
  image is pushed: a failed assembly (crane, the registry, the 30 GiB disk limit) then fails the pause and the
  sandbox runs on, instead of a 204 followed by lost files. autoPause runs four pauses at a time, since each now waits
  for its image.
- A named snapshot taken again keeps only its newest ready build, so the stored size billed is that of the one image
  kept (keeping older builds kept their images unbilled). The size is the bytes counted while the archive is checked,
  not a HEAD that could fail and bill 0.
- The wake checks the location's token before the sandbox's own, and a resume gives up before its lease lapses, so a
  second caller cannot take over a resume still starting the sandbox.
- Concurrent connects of one paused sandbox (an SDK retry, autoResume traffic) must start it once.
- A resume or fork that skipped the quota would let a project exceed its sandbox caps by pausing and resuming.
- D9: suspension keeps the tenant's files but must not let them run; the wake answers 403 so the proxy does not keep
  retrying for the length of the suspension.
- A build pod with a limit and no request requests the limit; no 30 GB worker has 30 GiB allocatable (seen on the lab:
  Pending, "Insufficient ephemeral-storage"). `crane append` keeps a Docker base image's manifest type, which Zot
  refuses without the compat setting.

**Diagrams updated:** C3 (pause and snapshots component and its flows, the proxy's wake), C4 (the fence rule for the
portal).

## 2026-11-08: MCP gateway template for E2B's `Sandbox.create(mcp=...)` (SB8)

**What changed**

- New component inside sandboxes: `cmd/mcp-gateway`, ported from the earlier implementation with its catalog
  (`catalog.json`, 47 servers, regenerated by `gencatalog.py`). The E2B SDK starts it in a sandbox of the new built-in
  template `mcp-gateway` (`deploy/templates/mcp-gateway`: the base, the gateway, the package servers pinned), and talks
  MCP to `:50005/mcp` through `sandbox-proxy` with a bearer only it and the sandbox hold.
- The E2B create accepts `mcp` when it is an object (was refused with 400) and drops it after that check: not stored,
  not logged. The OpenAPI document says so.
- The package servers run on a Node 22 of their own in the image; the base image's Node 20.9 could not start `brave`,
  `firecrawl` or `mongodb`. `mcp-gateway pull`, the template's build check, now starts every package server and asks
  for its tools instead of only looking for the binary.
- `build.sh` builds `mcp-gateway` with the other templates (repository root as the `src` context); the
  `sandbox-templates` workflow also runs on changes under `cmd/mcp-gateway/`, and pins the image in
  `deploy/templates/images.yaml` like the others, from where the registry stage copies and pre-pulls it.
- `tests/e2b-compat/mcp.py` (gateway, tools, auth, keyed server with a dummy key, unknown server) and `catalog.py`
  (every built-in template, `mcp-gateway` included).
- Review fixes: a remote server's headers (its key) go only to that server's own scheme and host, so a redirect
  elsewhere does not carry them; each package server gets a short allowlist of the gateway's environment plus its own
  config instead of all of it (no `GATEWAY_ACCESS_TOKEN`, no other server's key, no sandbox `envVars`); vendor
  telemetry off by default (`DO_NOT_TRACK`, desktopCommander's, mongodb's and onnxruntime's switches); the build check
  runs with a throwaway `HOME` and `TMPDIR`, so the image no longer ships a desktopCommander client id with telemetry
  on, a mongodb log or an onnxruntime device id and session file, and the build fails if such state is left.
- From the lab drill: `sandbox-init` drops `KUBERNETES_*` like `PROXCLOUD_*` (the kubelet sets
  `KUBERNETES_SERVICE_*` and `KUBERNETES_PORT*` in every container even with service links off), and the API refuses
  `envVars` with either prefix. `node-setup` writes runsc `allow-suid = "true"` by default (`RUNSC_ALLOW_SUID`,
  installer `sandbox.allow_suid`), so `sudo` works in sandboxes as on E2B; it failed in the base template with
  "effective uid is not 0 ... nosuid". Security effect in `docs/managed-sandbox.md` §1.4. Default chosen pending the
  owner's decision (the earlier implementation's owner approved it for E2B parity).
- Second review, docs only: `docs/managed-sandbox.md` §9.2 now says the per-server allowlist is environment hygiene,
  not a boundary (every package server runs as root like the gateway and can read the config, the token file and the
  gateway's `/proc/<pid>/environ`); §1.4 says `allow-suid` is node-wide, so it also covers the gVisor build and
  snapshot pods; §5.3 says sandbox-init's own `/proc/1/environ` keeps the variables it strips for its children;
  §9.2 lists desktopCommander's feature-flag fetch and build-time install event, which no switch turns off.
- Diagrams: C3 sandbox diagram (node `mcp-gateway`, edge from `sandbox-proxy`), C3 component row "MCP gateway".

**Why**

E2B's MCP support is part of the SDK surface agents use, and the earlier implementation had it; without it every
`mcp=` create failed. The gateway runs inside the tenant's own sandbox, so the servers' keys never pass through the
platform: they go from the SDK to the sandbox, the portal refuses only a malformed field and keeps nothing of it, and
the sandbox carries no platform credential the servers could read. The Node and build-check changes come from the lab
run: three catalog servers were installed but could not start on the base image, which only a start shows.
The review fixes keep each key with the one server it is for: a third-party server that redirects, or a package server
that reads its environment, saw the tenant's key or the gateway's bearer before. State written by the build check
would have given every sandbox the same vendor client id with analytics on. The `KUBERNETES_*` variables pointed
sandbox code at the cluster's API server for nothing, and sudo is what E2B templates and agents expect to work.
The second review's doc changes stop §9.2 promising more than the code does: a reader planning around "a server never
sees another server's key" would be wrong, since any server can read the root-only files as root.

## 2026-11-08: Custom sandbox templates: build pods, a build account per project, pruning through the OCI API (SB6b)

**What changed**

- The E2B v3 template API (`POST /e2b/v3/templates`, files, builds, build status, tags, delete) and the template list,
  alias and get with the project's own templates, ported from the earlier implementation
  (`internal/platform/project/e2b_templates.go`, `e2b_template_base.go`); records in the new table `sandbox_templates`.
  A ready build is a template for the project's sandboxes on the E2B and the native create.
- New container: the template build bucket (`sandbox.registry.builds_bucket`, RustFS or RGW, its own service user),
  set on the sandbox provider as `config.sandbox.buildStorage` with its keys in the secret. The portal streams contexts
  into it (one PUT up to 16 MiB, else a multipart upload, `UNSIGNED-PAYLOAD` for both) and deletes a template's contexts
  with it.
- Build pods in namespace `sbx-build` on the sandbox cluster (`installer/playbooks/templates/sandbox-builds.yml.j2`,
  stage 55 (registry)): fetch with presigned GETs for the endpoint the nodes reach, base pulls, kaniko offline with no
  credential, crane push. Its own egress policy (internet minus private ranges, port 25 closed, the registry and the
  bucket alone), the registry CA for crane, the portal's Role (pods, ConfigMaps, `create`/`patch` on Secrets) and a
  `patch`-only Role for the account sync. The workers' VM firewall gets one rule more for the bucket
  (`SandboxFirewall.BuildStorageAddress`, Proxmox `config.sandbox.buildStorage`, stage 60).
- Registry accounts: the shared `push` account is gone; the account sync writes `build-<project>` (reads `library/**`
  and `t/<project>/**`, writes `t/<project>/**` only) into `sbx-build` as `registry-build-<project>`, and a static `gc`
  account reads and deletes `t/**`. The sync's admission policy allows that one Secret name pattern in `sbx-build`.
- `fromImageRegistry` types `registry` and `gcp`; `aws` is refused, so the AWS SDK's ECR client is not a dependency.
- Jobs `sandboxBuildSync` (every minute) and `sandboxRegistryPrune` (hourly, `config.sandbox.registryPrune`, the `gc`
  account, `config.sandbox.registryCa`); debug triggers `run-sandbox-builds` and `run-registry-prune?grace=`.
- Console: a Templates tab on the Sandboxes page (`/project/{id}/sandbox-templates`: list, build logs, delete); the admin
  sandbox provider form edits the build bucket, the prune mode, the gc account and the registry CA.
- Project teardown deletes the project's templates, their build pods and contexts, and its images under
  `t/<project>/` with the `gc` account (following `registryPrune`).
- The build limit (2 per project) is counted and the pod started under a Postgres advisory lock per project; a
  template keeps its last 10 builds plus any a tag names or that is building; a project's contexts are capped at
  10 GiB (oldest past the presigned URL's lifetime evicted first, else 507), and the upload URL and the upload pass the
  usage gate. The build namespace's Cilium policy has an explicit empty ingress rule (default deny).

**Why**

- Tenants of the E2B SDKs build their own templates (`Template.build`); without it only the operator's built-in
  templates existed.
- EE pushed every tenant's builds with one robot that could overwrite any tenant's template; a build pod is customer
  code on a shared node, so its push credential is now its own project's, and no account but `admin` writes
  `library/**`.
- EE's build pods downloaded their contexts from the portal. The workers reach the object store (layer 1 can open one
  address) but not the portal, which the plan keeps off the CPU workers (only the system node reaches it, for wake);
  presigned GETs need no portal route and no bucket key on the cluster.
- EE pruned through Harbor's API; Zot speaks the OCI distribution API, with which the same live-set rules apply.
- ProxCloud runs on Proxmox only, so an AWS SDK client for one `fromImageRegistry` flavour was not worth carrying; an ECR
  token used as a registry password covers the same images.
- Review of the first cut: 10 failed build requests trimmed away the build `default` named (the template stopped
  resolving and the prune lost its image); parallel build requests all passed the count and started 3 pods for a
  limit of 2, so one project could fill the quota every project's builds share; contexts had no cap and no usage gate
  on the object store that also holds the registry's blobs; and the prune treats a repo of an unknown project as
  foreign, so a deleted project's images would have stayed forever. `ingress: []` is no ingress section to Cilium,
  and `sbx-build` carries no tenant label for the cluster-wide rule.

**Diagrams updated:** C2 (template build bucket, build pod flows), C3 (custom templates component, the account sync's
accounts), C4 (the fence rule for the bucket).

## 2026-11-08: The sandbox registry: Zot on the services cluster, a pull account per project, pinned built-in images (SB6a)

**What changed**

- New container: the sandbox registry, Zot (minimal build, digest-pinned) on the services cluster behind one MetalLB
  address, TLS from a CA of its own, its blobs in a bucket of the object store: RustFS on Standard, RGW on Full,
  through a service user limited to that bucket (`files/rustfs-bootstrap.py` learned plain buckets, RGW and external
  stores). Installer stage `55-sandbox-registry.yml` (also in `make upgrade`), on when `sandbox.registry.address` is set.
- `sandbox-proxy registry-users` (`internal/sandboxproxy/registryusers.go`), a native sidecar of Zot: from the sandbox
  cluster's tenant namespaces it writes Zot's users and access rules (`pull-<project>` reads `library/**` and
  `t/<project>/**`, `pull-nodes` reads `library/**`, `push` writes `t/**` only, `admin`) and one pull Secret per project;
  project passwords are an HMAC of the account name, so nothing is stored per project. Its identity on the sandbox
  cluster (`deploy/sandbox-cluster/registry.yaml`) lists namespaces and touches only the two Secret names it writes.
- Sandbox pods name their project's Secret for every image on the registry's host; the portal no longer copies one
  shared pull Secret into every project namespace.
- Built-in images: `deploy/templates/` (from the earlier implementation, minus `mcp-gateway`; the desktop image without
  Chrome and VS Code), the `sandbox-templates` workflow (ghcr, then a pull request that pins the digests) and the pin
  file `deploy/templates/images.yaml`. Stage 55 copies every pin and the release's sandbox-proxy in by digest, pre-pulls
  them on every node (`template-prepull`) and makes containerd trust the registry CA for that address alone
  (`registry-trust`). Stage 56 runs sandbox-proxy from the copy; stage 60 resolves `pin:<name>` templates and sets
  `templateRegistry` and `imageAdoption`.
- Image adoption ported: job `sandboxTemplateAdopt` (`project.AdoptSandboxImages`) moves a built-in template to the
  digest the prepull runs once every node has it, with a compare-and-set write (`externalservice.SetTemplateImage`) and an
  audit event. The admin form edits `templateRegistry` and `imageAdoption`.
- Layer 1: `config.sandbox.registry` adds one rule to the workers' generation, TCP out to the registry's address and
  port (`SandboxFirewall.RegistryAddress`).

**Why**

The nodes pulled templates straight from public registries (plan §6: until SB6a), and the earlier implementation gave
every tenant namespace the same pull account, so a node escape read every tenant's templates and a compromised build
could overwrite another tenant's. A registry of the platform's own, with one account per project and a push account
that cannot touch `library/**`, closes both; digest pins plus prepull plus adoption mean a new image reaches a sandbox
only after every node has it. Zot over distribution: garbage collection while serving, access rules reloaded without a
restart (measured), one binary. The account sync derives the accounts from the cluster instead of the portal writing
registry config, so the portal gains no credential for the services cluster.

**Review fixes (same PR)**

- `registry.yaml` gained the ValidatingAdmissionPolicy `sandbox-registry-users-pull-secrets-only`: the sync's identity
  may create and update only `kubernetes.io/dockerconfigjson` Secrets named `sandbox-template-pull` in `sb-*` and
  `sandbox-registry-nodes` in `sandbox-system`. Why: RBAC cannot limit `create` by name, so the role alone could create
  a service-account-token Secret named `sandbox-template-pull` in `kube-system` for a controller's account and read the
  token the controller filled in, a cluster-admin token held on the services cluster.
- After a sidecar restart with a failing namespace list the sync keeps Zot's config on disk instead of writing the
  static users only. Why: every project's pulls failed until the next successful list.
- `sandbox-proxy` refuses an unknown subcommand. Why: an image older than `registry-users` served instead, and Zot
  waited for a readiness that never came with no cause in the log.
- `registry-trust` runs busybox pinned by digest (D11); the workflow builds pull requests in a job with a read-only
  token and pushes only from the other events.

**Merged with SB5 (main after #120)**

- The registry design is section 6 of `docs/managed-sandbox.md` now, after SB5's E2B section 5; every reference moved.
  Why: SB5 landed first and its own section and references kept the number.
- One sandbox provider from stage 60 carries both sides' keys: `envd` and `domain` (SB5) and the `pin:` templates,
  `templateRegistry` and `imageAdoption` (SB6a). The admin form edits all four, and a save keeps the template fields
  the one-line list cannot show (SB5's `mergeTemplates`). Why: either branch alone wrote a provider without the other's
  keys, and a form missing a field would have saved it empty.
- `deploy/templates/build.sh` builds every built-in template (SB6a) with SB5's pinned ijavascript commit in the
  code-interpreter image.
- C1 and C2 say which images the sandbox nodes take from the registry (templates, `sandbox-proxy`) and that SB5's
  runtime image still comes from `images.registry`. Why: stage 55 (cluster) applies `node-setup` before the registry
  stage exists, so "every runtime image from the registry" was not true once both were merged.

**Diagrams:** C1 (ghcr row), C2 (the registry container, its edges to the workers and the object stores, table row),
C3 (registry component and edges), C4 (layer-1 rule list). Measured on the lab: docs/managed-sandbox.md §6.6. The
review fixes change no diagram.
## 2026-11-08: E2B-compatible API, sandbox API keys, envd in sandboxes, MCP sandbox tools (SB5)

**What changed**

- Portal: `/e2b/*` (`internal/platform/project/e2b.go`), mounted next to `/api/v1` and public in `pkg/auth`; its own gate
  reads `X-API-Key` (or a bearer) and resolves it to the key's creator in the key's project. Sandbox create (v1 and v2),
  list, get, kill, timeout, refreshes, connect, network, logs, metrics and the built-in templates, in E2B's shapes and
  `{code, message}` errors; anything else answers 404 "not supported". `GET /e2b/openapi.json` is E2B's own document
  cut to those routes (`e2b_openapi_gen.py`), guarded by `TestE2BOpenAPIParity`.
- Sandbox API keys (D8, `e2b_keys.go`, table `sandbox_api_keys`): `e2b_` + 40 hex, one project each, acting as the member
  who made it, stored as SHA-256 only; `GET/POST/DELETE /api/v1/project/{id}/sandbox-api-keys` and the client console's
  Sandboxes > API keys tab (key shown once, then a hint). The project service view says whether the location offers the
  E2B API (`sandboxE2B`); the admin sandbox provider form edits the sandbox domain and an envd switch separately
  (`config.sandbox.domain`, `envd`) and keeps a template's start and ready commands when the template list is edited.
  Teardown deletes a DELETED project's keys.
- In the sandbox: `cmd/sandbox-init` (PID 1: user, envd, `/init`, start and ready commands, localhost relay) and
  `deploy/sandbox-runtime.Dockerfile` (envd built unmodified from e2b-dev/infra e85b9f5 plus sandbox-init), installed on
  every node by a new init container of `node-setup`; stage 55 pins its image and leaves the init container out where
  there is no sandbox domain, CI builds `proxcloud-sandbox-runtime`. Sandbox pods get a readiness probe on the ready
  marker, which sandbox-init drops while a crashed envd restarts.
  Built-in templates `base` and `code-interpreter-v1`: `deploy/templates/` and `build.sh` (pushed by hand until SB6a's
  workflow); stage 60 registers a provider with a domain with envd on.
- MCP client toolset: `list_sandboxes`, `create_sandbox`, `exec_in_sandbox`, `get_sandbox_logs`, `set_sandbox_timeout`,
  `delete_sandbox` over the native routes.
- `tests/e2b-compat/compat.py`: the stock SDKs end to end (commands, streaming, files, preview URL, metadata, egress,
  cross-project key, code interpreter). `docs/e2b-compat.md`: what works, what differs and what does not, and why.
- C2: the sandbox cluster row had two sentences starting "Built by installer stage 55"; merged into one.

**Why**

- The plan's SB5 (§11, D8): the E2B SDKs are how agents use sandboxes, and a key must not reach every project of its
  user the way a PAT does, so keys are project-scoped and stored as hashes.
- `/e2b` is a second door to the same sandboxes. If it had its own create, a suspended project or a provider whose
  release gates fail would run sandboxes through it, so it calls the native gate, quota and create (proved by
  `test/integration/sandbox_e2b_test.go`, which fails with the gate calls removed).
- autoPause, autoResume, templates builds, snapshots and MCP are refused with 400 or 404 instead of being accepted and
  ignored: without pause (SB7) an autoPause sandbox would be deleted at its timeout and its files lost.
- `PUT /e2b/sandboxes/{id}/network` is a mutation the native allow-list of a DISABLED project does not hold, so it is
  refused there too (409).
- envd with no access token serves every request, and a restarted envd has none until its `/init`; sandbox IDs are in
  every shared preview URL, so that window must not be reachable. Readiness, not just startup, now follows the marker.
- One domain field that also switched envd made every edit of an SB4 provider (domain, no envd) save an empty domain,
  which breaks its published ports; a site without envd would also pull a runtime image no release had yet.

**Diagrams updated:** `c1-context.md` (registry images), `c2-containers.md` (API box, sandbox cluster row), `c3-components.md` (sandbox diagram: E2B API and envd; E2B component row).

## 2026-11-08: Sandbox ports in public: sandbox-proxy with TLS, entry appliance, wildcard certificate, wake (SB4)

**What changed**

- `cmd/sandbox-proxy` + `internal/sandboxproxy`, ported from the earlier implementation: `<port>-<id>.<domain>` to the
  ready pod, envd's control routes refused, the traffic token enforced, wake on a miss. New: it terminates TLS itself
  (`SANDBOX_TLS_DIR`, the mounted Secret read again on renewal through `pkg/certfile`, moved out of `csigw`), waits
  for its first certificate while alive and not ready, and a `cert-sync` mode. The forwarded-host trust is gone.
  Manifest `deploy/sandbox-cluster/sandbox-proxy.yaml`, image `deploy/sandbox-proxy.Dockerfile` (CI builds
  `proxcloud-sandbox-proxy` with the other images).
- Installer stage 56 (`56-sandbox-edge.yml`, also in `make upgrade`): `sandbox-proxy` on a MetalLB address; on the
  services cluster an issuer (`acme` DNS-01 with RFC2136 to PowerDNS, `secret`, or `selfsigned`), the wildcard
  `Certificate` and `cert-sync`, which copies it to the sandbox cluster with a credential limited to one Secret; on
  PowerDNS the wildcard record and a TSIG key allowed to update that zone alone, from the services network; the entry
  appliance VM in its own pool. Stage 10: pool `proxcloud-sandbox-entry`, role `ProxCloudSandboxEntry` for the portal,
  `NoAccess` for the CSI and services CAPMOX tokens. Stage 60: the Proxmox provider's `config.sandbox.proxy`.
- Portal: the layer-1 group admits the entry appliance's vnet address alone to `sandbox-proxy`'s address
  (`SandboxFirewall.entryRule`); the sync keeps the appliance's firewall and HAProxy config (`pve.SandboxEntry`, the
  P8-1 render and push), touching only a VM tagged `proxcloud-sandbox-entry`. `POST /api/v1/internal/sandboxes/{id}/wake`
  (public path, a sandbox provider's `proxyWakeToken` as bearer; 404 for every sandbox until SB7). Native action
  `GET_ACCESS` returns a sandbox's host pattern and traffic token from the live CR.
- Fixed in stage 55 on the way: `-o jsonpath={.data.admin\\.conf}` lost its backslash to the command module's word
  splitting, so the wait for the sandbox cluster's kubeconfig could never succeed.
- After review, same PR: `sandbox-proxy` runs on a node group of its own. Stage 55 adds `sandbox-system` when a domain
  is set: its Machines carry `node-restriction.kubernetes.io/proxcloud-system` (new chart value `machineLabels`, which
  CAPI copies onto the Node) and the taint `proxcloud.io/sandbox-system`, which MetalLB's speaker tolerates (new chart
  value `proxmox.metallb.speakerTolerations`, empty for tenants, so their clusters render as before). The proxy
  requires that label, no preferred fallback. Chart 0.1.8. cert-sync copies only a certificate valid now and for
  `*.<domain>`. The entry appliance gets one-hour idle timeouts, and the sync touches it only in its own pool
  (`config.sandbox.proxy.entry.pool`), not merely when tagged. Stage 56 leaves the proxy's wake URL unset until SB7.

**Why**

- D15 (after SB0): a Gateway in the sandbox cluster needs kube-proxy replacement, which the chart's Cilium does not
  run, so TLS ends in the proxy and nothing else is added to the cluster that runs tenant code.
- D5: the key that changes DNS must not live where an escape could reach it, so cert-manager and the TSIG key stay on
  the services cluster and only the certificate crosses, with a credential that can write nothing else.
- D4: no Octavia; the P8-1 appliance already does TCP passthrough with a checked reload through the guest agent, so
  the entry reuses it rather than adding an ingress. Its pool gets its own narrow role because it faces the internet.
- A tenant using the native API could set `allowPublicTraffic: false` but had no way to learn the token it then needs.
- The system node group: a kubelet may read the Secrets of the pods bound to its node, so a gVisor escape on a node
  with a proxy pod would get the wildcard key (every tenant's host) and the wake token. Only a label the kubelet cannot
  set itself (NodeRestriction) can be trusted to mean "no tenant code here", hence CAPI's label propagation rather than
  `--node-labels`. A tag on a VM is set by whoever owns the VM, and the portal's `/pool` role reaches tenant VMs, so
  the appliance check needs the pool as well. The wake URL stays off because nothing can be resumed before SB7 and
  every unknown host would otherwise cost an unauthenticated call to the portal.

**Diagrams updated:** `c1-context.md` (sandbox ports, PowerDNS and ACME roles, images), `c2-containers.md` (entry
appliance, certificate copy), `c3-components.md` (sandbox proxy, entry appliance, `GET_ACCESS`, diagram), `c4-code.md`
(layer-1 entry rule).
## 2026-11-08: SB3 live drills: sandbox minutes, isolation repair, stage 60 registers the sandbox provider

**What changed**

- `pricing.advanceWatermark`: a row whose `DeletedAt` is past the charge's cycle timestamp moves the item's watermark to
  `DeletedAt`, not to the cycle.
- `billingresource.SandboxProvider`: the billed window starts at the minute `runningSince` falls in
  (`Info.CreatedAt` and `billedEnd` cut to the minute), and is the runtime rounded up to whole minutes, at least one.
- `pve.ReconcileIsolation`: the rule compare includes `enable` (`sameLiveRule`), and the rules it writes carry
  `enable: 1`, so a DROP or project ACCEPT disabled by hand is rewritten by the next sync.
- `project.sandboxServiceOf` falls back to a `DISABLED` sandbox provider, so a create that names no service is
  refused with 503 instead of being handed to Proxmox.
- Installer: stage 55 also keeps `generated/sandbox-portal.kubeconfig` (service account `proxcloud-system/proxcloud`);
  stage 60, with `sandbox.enabled`, registers `<provider> Sandboxes` with it, stored `DISABLED`, templates and limits
  from `sandbox.templates` / `sandbox.limits`, first run only.

**Why**

- Measured on the lab with the SB3 RBAC applied: every ended sandbox paid one minute more than its runtime rounded up
  (39 s → 2, 4 min 50 s → 6, 9 min → 10). The engine bills every clock minute an item spans, so a window starting
  mid-minute spans one more; and a row ended after a charge's cycle but before that charge ran was rated to its end
  with the watermark left at the cycle, so the next charge rated that last unit again. The second holds for hourly
  resources deleted in the minutes between the hour and the hourly charge.
- With the sandbox provider `DISABLED`, an API create naming no service answered "SANDBOX is not supported on a Proxmox
  provider" (400), which reads as a product limit rather than an operator switch.
- The SB3 review found the reconcile blind to `enable`: the isolation gate refused a disabled rule, but nothing
  repaired it, so sandboxes stayed refused until someone re-enabled it by hand.
- A site with `sandbox.enabled` had the cluster and the fenced workers but no provider for tenants to use: the
  operator had to build the kubeconfig and the provider by hand. Stored `DISABLED` because the fence gate needs a sync
  to have fenced the workers first, and a re-run must not undo an operator's status or template edits.

**Diagrams updated:** `c2-containers.md` (sandbox cluster), `c3-components.md` (billing resources), `c4-code.md`
(isolation invariants).

### Review fixes (same PR)

**What changed**

- `pve.deleteClusterRule` finds the rule to delete with `sameLiveRule` (enable flag included), not `sameRule`.
- Stage 60 skips the sandbox provider when any row has `config.provider: sandbox`, not when a row has the default name.
- Stage 60 takes the site's `sandbox.templates` as given; the default `python` template is used only when the site
  sets none.

**Why**

- With `sameRule`, a disabled copy of a project ACCEPT above its enabled twin made the sync delete the enabled twin
  (the lowest match) and keep the disabled copy, cutting traffic inside that project until the next sync.
- An operator who renamed the provider in the console got a second, disabled one on the next installer run.
- `pc` is a recursive merge of the defaults and the site, so a site could not drop the default template.

**Diagrams updated:** `c4-code.md` (isolation invariants).

## 2026-11-08: Sandboxes reach tenants: native API, billing, quota, suspension, release gates (SB3)

### Review fixes (same PR)

**What changed**

- New minutely job `sandboxStateSync` (`syncjob.RunSandboxState`, at :10, debug trigger `run-sandbox-state`): every
  enabled project's `SANDBOX` rows off the sandbox cluster before the minutely charge. `EXEC` records the read too.
- `sandbox.SyncProvider.KeepUnread` (replacing the never-called `Linger`): a vanished sandbox's row ends
  (`sandbox.MarkVanished`) and is archived; a row never read Ready gets its start from its last pending read
  (`seenPendingAt`, stamped on every read of a PENDING sandbox) or its create. Delete, the suspension's delete and the
  teardown read each sandbox first and end rows whose sandbox is already gone the same way.
- `sandboxUsageGate` refuses create, `EXEC` and `SET_TIMEOUT` on a `DISABLED` provider (503).
- `pveQuotaLimits` and the Proxmox bootstrap ignore the sandbox quota keys when deciding whether a project has its own
  Proxmox quota.
- `deploy/sandbox-cluster/rbac.yaml`: a ValidatingAdmissionPolicy refuses the NodeRestriction probe identity every
  write that is not a dry run.

**Why**

- A sandbox row was the create payload until a list, a delete or the 15-minute sync read it; exec did not. An API
  user who only ran `EXEC` and let each sandbox time out before the next sync was never billed (archived `PENDING`,
  nothing to rate). The charge does rate archived rows, so the fix is that every ended row carries a start.
- Disabling a provider is how an operator takes it off: tenants could still create through `x-service-id`.
- A project attached to sandboxes before Proxmox held only sandbox keys, which counted as "its own quota" and made
  every Proxmox key unlimited.
- The impersonation grant allows a real Node create, not only the dry run: a leaked firewall token could register
  a Node and receive tenant pods until the fence gate noticed.

**Diagrams updated:** `c3-components.md` (sync job, billing resources).

**What changed**

- Project cloud routes serve `SANDBOX`: create (a create with no service goes to the project's sandbox provider),
  list with a live read-through, delete, and the actions `EXEC`, `GET_LOGS`, `SET_TIMEOUT`, `REFRESH`
  (`internal/platform/project/cloud_sandbox.go`, `cloud_writes.go`). Bootstrap attaches projects to a sandbox
  provider (`BootstrapSandboxOnto`: namespace, ResourceQuota); the sync job keeps the rows (`syncSandboxService`).
- Billing types `sandbox` (per minute, `vcpus`, `ram_gb`, `gpu_count`, `gpu_model`) and `sandbox_snapshot` (GB-hour)
  in the billing registry and the catalog; seed rules marked PLACEHOLDER, in `seed-operator.py`'s `RULE_TYPES`. An
  archived row keeps its provider's earlier end (`archivedEnd`).
- Quota keys `sandboxes`, `sandboxVcpus`, `sandboxRamMb`, `sandboxGpus` (D10 defaults 5 / 16 / 32768 / 0,
  provider default `config.sandbox.projectQuota`), checked against the live sandboxes and carried by the namespace
  ResourceQuota; admin quota validation and the Quota tab take them.
- Suspension gate: create, `EXEC` and `SET_TIMEOUT` pass `refuseNewUsage` (and the allow-list from #84) and the
  billing profile check; `billingCloudSuspender` deletes a suspended project's running sandboxes (D9).
- Project teardown deletes sandboxes and the `sb-<project>` namespace first, and retries while either is left.
- Release gates: a sandbox provider names its workers' Proxmox provider (`config.sandbox.proxmoxServiceId`); the
  portal checks NodeRestriction (dry-run Node creates impersonating a node, `rbac.yaml` grants exactly that
  impersonation to the firewall service account), the isolation DROPs (`pve.CheckSandboxIsolation`) and the worker
  fence (`pve.CheckSandboxFence`, read-only). Admin create or update leaving a sandbox provider live answers 409 when
  one fails; every sandbox create, exec and timeout extension checks them again (cached a minute, fail closed).
- Consoles: client Sandboxes page (create, run command, logs, extend, delete); admin Sandboxes provider form, detail
  tab with a release check, project Quota tab keys.

**Why**

- The plan's release rule: no tenant may run code before layer 1 (SB2b), the suspension gate, quota and billing are
  all in place, so the routes, the gates and the money land in one phase.
- Each gate is checked by what it protects against, not by the configuration that should produce it: the
  NodeRestriction probe asks the API server with a node's identity (Kamaji's default list lacks the plugin, SB0),
  the isolation and fence gates read PVE with the portal's own token. A gate that stops holding later stops new
  sandboxes at the next minute.
- Sandboxes are disposable and bill by the minute: on a suspension, pausing them would keep capacity held for an
  unpaid account, so they are deleted (D9). A project's sandbox namespace outlives no project.
- An archived sandbox row was billed to its archive time, minutes after it ended (rows linger for the minutely
  charge).

**Diagrams updated:** `c2-containers.md` (sandbox cluster), `c3-components.md` (external services, sandboxes, billing
resources, sync job, diagram), `c4-code.md` (C4.3 keys, new C4.5, teardown sequence).
## 2026-11-08: SB2b follow-ups: host ICMP anti-spoof guard, CAPI off the sandbox pool, SNAT message

**What changed**

- New installer artefact `sandbox-icmp-guard.py` + a systemd service and one-minute timer
  (`proxcloud-sandbox-icmp-guard`), installed by stage 55 on every `pve` node when `sandbox.enabled`. It reads each
  local sandbox-pool worker's `ipfilter-net<N>` from PVE's cluster config and installs a host nftables chain
  (`table bridge proxcloud-sandbox`, prerouting priority -300, ahead of PVE's `vm-out`) that drops an ICMP/ICMPv6 error
  leaving a worker's tap whose source is not that worker's pinned address. Documented as layer 1b in `c4-code.md` C4.1
  and `managed-sandbox.md §2.6`.
- Stage 10 gives `capmox@pve!capi` (the services cluster's CAPMOX token) `NoAccess` on `/pool/<sandbox pool>`, a token
  row beside the existing `csi@pve` user row. Its identity check now reads each token's effective rights on the pool
  AND on every worker VM (`/vms/<id>`), not only `/pool/<pool>`: the portal must hold the guard role alone, the CAPI
  and CSI tokens nothing.
- `sandbox.network.snat`, left without a default on purpose, now fails stage 55 with a message that says exactly what
  to set and why (the sandbox's own egress address so abuse reports name it, not the nodes/portal/tenants; or `node`).
- Review follow-ups to the guard: it now drops any IPv4 frame from a worker's tap whose source is outside its
  `ipfilter` (not only ICMP errors); it reads every worker's config from `/etc/pve/nodes/*/qemu-server` and pins it on
  every node, tap present or not; `!` nomatch entries are excluded ahead of the allow list, and non-CIDR entries are
  skipped (fail closed) instead of breaking the ruleset; drop rules carry counters. Stage 55's check also requires the
  timer active and the last guard run successful, since the chain is legitimately empty before workers exist. New
  installer test `tests/test_icmp_guard.py`.

**Why**

- PVE's bridge firewall accepts ICMP error types in `vm-out`/`vm-in` before the per-NIC `ipfilter` and the DROP policy,
  so a worker could forge their source and reach PVE host input and node addresses off-path (lab, PVE 9.2). The VM
  firewall cannot close it; a host rule ahead of PVE's chain can. The guard mirrors `ipfilter`, so it drops nothing
  PVE's anti-spoof would allow, and the timer keeps it current well inside a new worker's 20-minute unsecured taint. It
  is the installer's and not the sync's because the portal's PVE token reaches the API only, never a node shell.
- Through `/pool` the services CAPMOX token inherited `ProxCloudCAPI` (clone, config, power, migrate) on the sandbox
  workers, VMs that run tenant code; it drives only the services and tenant clusters and never the sandbox, which runs
  through `capmox@pve!sandbox`. A stray per-VM ACL or a group grant would also be invisible to a pool-only check.
- The review found PVE's `pre-vm-out` also accepts conntrack established/related before `ipfilter`, so a forged packet
  matching a flow tracked on the node's bridge passes PVE whatever its protocol; pinning every source closes that too
  and is no stricter than `ipfilter` itself. A worker that live-migrates or HA-restarts already runs tenant pods (no
  unsecured taint), so the old "tap must be up here, config under this node" rule left it unpinned for up to a minute
  or more. One malformed `ipfilter` entry used to make `nft -f` fail for the whole node, leaving every worker there on a
  stale table.

**Diagrams updated:** `c4-code.md` (C4.1 layer 1b).

## 2026-11-07: SB2b review fixes: pin, datacenter switch, node addresses, re-taint

**What changed**

- `pve.SandboxPass`: a filter counts as pinned only when it holds one worker-range entry and that is a host;
  `StartSandboxPass` reads the datacenter firewall switch and, with it off, `Secure` still writes the worker's
  firewall but returns `ErrSandboxUnenforced` and never reports it Secured. New `Client.NodeAddresses`: every IPv4
  address on every node interface.
- `syncjob.reconcileSandboxWorkers`: the internet set also leaves out every node address and `config.sandbox.snat`;
  a node that does not report its networks stops the pass; the Node's address is passed to `Secure` only while the
  worker is tainted; a cleared worker that fails, reads back not in place or loses its pin gets the taint back.
- Stage 55: the SNAT dummy interface drops new connections to its address in `INPUT` (`pre-up`). Stage 60 writes
  `config.sandbox.snat`. `unsecuredMinAgeMinutes` defaults to 20.

**Why**

- A worker range like `.10-.20` covers as CIDRs ending in one host, which the pass read as a pin: every unjoined
  worker lost its own address and never joined.
- With the datacenter firewall off PVE applies no VM rule, yet workers read back in place and lost their taint.
- The deny list held only bridges with a gateway: a node's PVE API and ssh on another uplink, and the SNAT address on
  a dummy interface, stayed in the internet set, and the SNAT address put the exit node's API and ssh on a new,
  often public, address. Found by review, confirmed on the lab (pveproxy answered on the SNAT address).
- The Node address is the kubelet's: trusting it after tenant pods land would let a lost pin move to another
  worker's address. A partial node read must not shrink the deny list (layer 0 refuses the same way). The taint only
  ever came off, so a worker unfenced later kept taking tenant pods. CABPK can refresh the token shortly before the
  Node registers, so 15 minutes could end a few seconds early.

**Diagrams updated:** `c4-code.md` (C4.1 layer 1).

## 2026-11-07: The sandbox workers' VM firewall, the unsecured taint and their own egress address (SB2b)

**What changed**

- `pve.StartSandboxPass` / `Secure` / `Sweep` (`internal/cloud/pve/sandboxfw.go`): every VM of the provider's
  sandbox pool gets `firewall=1` on each NIC, VM options with both policies `DROP`, `ipfilter` and `macfilter` on and
  DHCP, NDP and RA off, and as its only rule a reference to one cluster security group per generation
  (`sbx<pool hash><content hash>`, with IP sets `-n` for the workers and `-o` for the internet minus every private and
  denied range). Every rule ACCEPTs: the control plane's API and konnectivity ports, DNS to the configured resolvers,
  VXLAN, Cilium health, MetalLB memberlist and the kubelet between workers, the kubelet from `kubeletSources`, the
  internet. `ipfilter-net0` holds the worker range until the Node joins, then the Node's address, pinned once, plus
  the MetalLB range; a NIC off the sandbox vnet gets an empty filter. A generation a worker uses that differs from the
  computed one fails the pass (`ErrSandboxDrift`) instead of being rewritten. New client calls for VM rules and options
  and for cluster IP sets.
- `syncjob.reconcileSandboxWorkers`, run with the capability detection each cycle: reads `config.sandbox` (`pool`,
  `nodes`, `loadBalancers`, `dns`, `kubeletSources`, `unsecuredMinAgeMinutes`) and `secret.sandboxKubeconfig`, takes the
  control plane address from that kubeconfig, fences each worker, then removes the `proxcloud.io/unsecured` taint
  from a worker read back in place, pinned to its Node's address and at least 15 minutes old. `kamajik8s` gains
  `SetNodeTaints` (merge patch guarded by resourceVersion) and `Server`.
- `deploy/sandbox-cluster/rbac.yaml`: ServiceAccount `proxcloud-system/proxcloud-firewall`, nodes get, list, patch.
- Installer: stage 10 adds role `ProxCloudSandboxGuard` (`Pool.Audit VM.Audit VM.Config.Network`) on
  `/pool/<sandbox pool>` for `proxcloud@pve` and its token, `NoAccess` there for `csi@pve`, and checks the token's
  effective rights on the pool. Stage 55 taints the node group, requires `sandbox.network.snat` (or `node`), writes the
  sandbox's SNAT address as an ifupdown2 dummy interface on the exit node (root ssh, group `pve`), turns the subnet's
  PVE SNAT off and deletes the rules PVE leaves, mints `generated/sandbox-firewall.kubeconfig`, and no longer waits for
  the agent-sandbox controller. Stage 60 writes `config.sandbox` and `secret.sandboxKubeconfig`.

**Why**

- Layer 0 sees routed packets only and leaves the services network open (tenants need it): a foothold on a worker
  still reaches the DBaaS load balancers and other tenants' control planes, the vnet gateway is a PVE node's own
  address, and nothing stopped address spoofing inside the vnet. Only the VM firewall sees every frame of a worker.
  The CAPMOX workers have no `SecureVM` and the chart no NIC firewall field, so the portal applies it after the
  clone, in the pass that already walks each provider.
- All-ACCEPT rules under DROP policies make the reconcile safe without ordering: PVE adds rules on top and has no
  atomic replace. Content-hashed generations make a change a switch rather than an edit.
- The Node address is the kubelet's to write; it is trusted once, while the taint keeps tenant code off, and pinned.
  The taint also covers the join token left on the worker's disk (CABPK TTL 15 minutes, SB0).
- The portal token inherited every privilege of `/pool` on the workers, guest agent and disk included, which a gVisor
  escape plus a portal bug could turn into a path back. An ACL on the pool replaces what `/pool` passes down there and
  nowhere else, so the role is narrowed exactly on the VMs that run tenant code.
- D14: abuse from tenant code must get the sandbox's address blocklisted, not the nodes' or the portal's. PVE SNATs
  to the exit node's own address and offers no other, so the rule lives on the exit node; with it missing the traffic
  leaves unrewritten and is dropped upstream rather than falling back to the node address.
- Kamaji's konnectivity server uses the default proxy strategy, so exec to a pod can go through another worker's agent:
  the kubelet port is open between workers, found on the lab when a second worker joined.

**Diagrams updated:** `c2-containers.md` (Sandbox cluster row), `c3-components.md` (Sync job, Networks and isolation
rows), `c4-code.md` (C4.1 layer 1 and diagram).
## 2026-11-07: tenant-side proxmox-csi settings and the PVE API forward removed (K8s-CSI, PR 4 of 4)

**What changed**

- `config.cluster.csiSharedStores` and `config.cluster.pveCsiUrl` are gone from the kamaji provider
  (`kamaji.ClusterDefaults.CSISharedStores`, `.PVECSIURL`). A new cluster gets proxmox-csi classes through the CSI gateway,
  or none; `sharedWorkers` keeps its tenant-side controller on the operator's token, now pointed at `pveApiUrl`.
- `pve.MintClusterTokens` mints the CAPMOX token alone (`ClusterTokenScope.CSIStorages`, `ClusterTokens.CSIID/CSISecret`
  removed). `RevokeClusterTokens` still deletes a `csi@pve!<id>` an older cluster holds.
- Admin create and update of a kamaji provider answer 400 to a `cluster` block that still sets either key
  (`externalservice.KamajiRemovedKeys`); an update that does not send the block passes. The admin form drops the keys on
  save, says so when the stored config has them, and no longer has the "PVE API for workers" field.
- Installer: the `pve-api` Service and EndpointSlice are no longer created (stage 50), and `services.pve_node_ips`,
  `services.network.pve_proxy_ip` and `services.kamaji.csi_shared_stores` are removed (preflight names them when a site
  still sets them). Stage 60 (`files/pve-forward.py`) deletes the forward on the services cluster when no
  `<id>-csi-config` there still holds a token and no managed cluster Application has StorageClasses without
  `proxmox.csi.gateway`, and otherwise names the clusters to move first; stage 60 stops sending the two keys.
- The "Changing a setting later" recipe in `docs/managed-k8s.md` drops the two keys from the `cluster` block it re-sends.
- The PR 3 migration action is unchanged, for sites with clusters made before the gateway.

**Why**

- PR 3's lab drill left no cluster on the tenant-side controller, so the setting only kept a way to hand tenants a token
  that opens every disk on a store. Removing it leaves the gateway as the one path, which is the owner's rule: no PVE
  credential in a tenant cluster.
- A stored key that silently stops doing anything would leave an operator wondering why new clusters have no classes;
  a 400 on write says so where the config is changed, and refusing only what the request sends keeps old rows editable.
- The forward existed only for tenant workers' proxmox-csi. Deleting it in stage 60, the stage `make upgrade` runs, is
  what reaches existing sites; checking the clusters' resource-set configs first keeps an upgrade from cutting off a
  cluster that has not been moved yet. The migration rewrites that config before it patches the Application, so the
  Application is checked too: a failed patch leaves the tenant-side controller on its old token, and removing the
  forward then would break its attach and delete until the migration is re-run.
- Every installer site's stored `cluster` block still holds the two keys, so the documented re-send recipe would now get
  the 400.

**Diagrams updated:** `c3-components.md` (Managed K8s create row). C1/C2 had no element or edge for the forward.

## 2026-11-07: Sandbox cluster setup and isolation drops for its network (SB2a)

**What changed**

- `deploy/sandbox-cluster/` (from the earlier implementation, EE): `node-setup` DaemonSet installing runsc with the
  systrap platform, RuntimeClass `gvisor`, the `CiliumNodeConfig` limiting socket LB to the host namespace, the Cilium
  guardrail with a TCP 25 deny, RBAC for `proxcloud-system/proxcloud` with no Secret access, agent-sandbox v1.0.9
  vendored with its licence, and `check-ipv4-only.sh`. node-setup refuses a host with IPv6. Left out: the NVIDIA
  branch and device plugin (SB9), the envd init container (SB5), EE's legacy egress policy (no old sandboxes here).
- Installer: `sandbox.*` keys; stage 10 creates pool `proxcloud-sandbox` and token `capmox@pve!sandbox` with a tenant
  cluster token's grants (token rows only) and checks it sees one ISO store; new stage 55 creates the vnet, applies
  an ArgoCD Application of the kamaji chart in `pc-sandbox` with no project label, checks NodeRestriction on its
  control plane, waits for the workers and applies the manifests, stopping on IPv6; stage 60 writes
  `network.sandboxCidrs` on the Proxmox provider. Filter `pc_sandbox_net_problem` checks the addresses and refuses
  an overlap with the tenant pool, the services, blocked and public networks; `pc_sandbox_guardrail_problem` refuses a
  services network the guardrail does not deny (a test keeps its list equal to `network-policy.yaml`). Stage 55 also
  refuses a VNI another vnet holds, and an `evpn`-isolation site without `sandbox.network.zone`. Stage 10 gives
  `capmox@pve` `PVEDatastoreAdmin` on a separate `sandbox.iso_storage`, which the ISO upload needs.
- `pve.ReconcileIsolation` takes the sandbox networks (`PVENetwork.SandboxCIDRs`, provider `network.sandboxCidrs`):
  the tenant pool's DROPs to the blocked networks also name them, and two new DROPs (`FORWARD`, `IN`) stop them
  reaching the pool, the management networks and `blockedCidrs`. An entry overlapping `cidrPool` or a blocked
  network (the management networks included) fails the reconcile before any write. A provider without the key gets exactly the old rule set.
- The rebrand gate's previous-backend check skips `deploy/sandbox-cluster/agent-sandbox/`.

**Why**

- SB0 measured both directions open: tenant VMs reached the sandbox workers on every port, Cilium's VXLAN included,
  and a worker's own namespace reached the NAS, the PVE API and the management host through the exit node's SNAT.
  The isolation rules already sit where routed traffic passes, so naming the sandbox subnet there is the smallest fix
  that closes both paths before SB2b's per-NIC firewall; measured on the lab, both directions now drop while the
  worker keeps its control plane and the internet.
- The cluster is the platform's, not a project's: no project label keeps it out of every portal sync and bill, and a
  token minted per installation keeps its CAPMOX credential off the services token. NodeRestriction and IPv4 are
  release gates (SB0), so stage 55 checks both instead of trusting the chart default and the vnet.
- The overlap checks exist because the DROPs are symmetric: a sandbox subnet over the management network would drop
  new connections from it to the nodes (PVE API, ssh), and one over the services network would cut tenants off their
  control planes. The services network stays open to the workers at layer 0 (tenants need it), so until SB2b only the
  guardrail keeps a sandbox pod off it, and that holds only if the network is in a range the guardrail denies.
- The vendored CRD contains the Kubernetes pod schema, which names another platform's in-tree volume plugin; the file
  must stay byte-identical to the release for its checksum, so the gate skips that directory instead.

**Diagrams updated:** `c2-containers.md` (Sandbox cluster row), `c3-components.md` (Networks and isolation row),
`c4-code.md` (C4.1 rule set and diagram).
## 2026-11-07: moving older clusters onto the CSI gateway (K8s-CSI, PR 3 of 4)

**What changed**

- New admin action `POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/csi-gateway` (`?dryRun=true`,
  `?force=true`; ADMIN_SERVICE_MANAGE), `project.MigrateClusterCSI`. It moves one cluster made with the tenant-side
  proxmox-csi controller (`csiSharedStores`) onto the gateway: adopt, switch, clean up, and answers a report.
- Adopt: the portal reads the cluster's PersistentVolumes through its Kamaji admin kubeconfig (`kamaji.TenantKubeconfig`,
  `kamajik8s.ListPersistentVolumes`), those of every other cluster of the provider, and the services cluster's own
  (`kamaji.ServicesPersistentVolumes`; `deploy/mgmt-cluster/rbac.yaml` gains `list persistentvolumes`).
  `planCSIAdoption` takes a disk into the `csiVolume` registry as the cluster's only when its PV is the one PV naming it,
  PVE lists it on one of the cluster's stores, it is attached to the cluster's workers and to no other VM, and no row
  holds it; a disk no worker holds needs the operator to name its PV (`?adoptDetached=`). Refusals carry their reason
  and stop the migration (409 with the report) unless forced; unnamed, unheld, unattached `-pvc-` disks are listed as
  orphans and left alone. Disks are listed with the gateway token, VMs and their configs with the portal's. A cluster
  being deleted is refused; PVs made between the read and the revoke are reported as `late`.
- Switch: `kamaji.SwitchCSIGateway` writes `<id>-csi-gateway`, cuts `<id>-csi-config` to the `csi-proxmox` namespace and
  pins the provider's chart (0.1.7 or later) with the gateway values in one Application apply.
- Clean up: the tenant's `csi-proxmox/proxmox-csi-plugin` Secret is deleted and `csi@pve!<id>` revoked
  (`pve.Client.RevokeClusterCSIToken`; `RevokeClusterTokens` uses it too). Re-running is safe.
- The portal now calls tenant API servers (only for this action): C2 edge `api -> svc`.

**Why**

- A disk's name says nothing about its cluster (`vm-9999-pvc-<uid>`), and under the old flow any cluster could create a
  PV naming any disk. Adopting what a PV names would hand an attacker's crafted PV the victim's disk for good, so a disk
  named by two clusters, attached to someone else's VM, or any disk while some cluster cannot be read is the operator's
  call, not the migration's. Being attached to the cluster's own worker proves nothing on its own: the old token let a
  cluster attach another's disk to its worker.
- Nobody else naming a disk proves nothing either (review of PR 3): the portal sees only its own provider's clusters, so
  a services-cluster disk (Kamaji etcd, registry, DBaaS, same `vm-9999-pvc-` names on `local-zfs` on the lab), a disk a
  deleted cluster left behind, or another portal's disk is named by nobody, and is detached during a pod restart, a
  drain or a hibernate. A crafted PV migrated in that window would have kept gateway access to it after the token went.
  The services cluster's PVs now count as claims, and a detached disk is adopted only by name from the operator.
  Attachments are kept per VM, so a disk on a worker and on a foreign VM is refused.
- PVE shows a `vm-9999-…` disk only to a token with `Datastore.Allocate` on its store, since VM 9999 does not exist to
  hold `VM.Audit` on. The portal token's listing came back without the cluster's disks on the lab (every PV read "not on
  PVE"), hence the gateway token for the listing.
- One apply, because both controllers elect a leader on the same leases in the tenant (names depend on the driver only),
  so the services-side one takes over as the tenant one goes to 0; a two-step switch would leave a window with no
  controller or two writers. The resource set does not delete what it stops carrying, so the old token's Secret is
  deleted by name, and the token is revoked last so a failed switch leaves the old controller working.
- Lab run on a cluster made with `csiSharedStores` on chart 0.1.6: a PV naming another cluster's registry disk blocked
  the run (409); without it the disk was adopted, the switch landed in about 10 s, the pod's data and a later detach,
  attach and expand went through the gateway, the tenant's Secrets held no credential and the token was gone.

**Diagrams updated:** `c2-containers.md`, `c3-components.md`.

## 2026-11-07: proxmox-csi controller on the services cluster (K8s-CSI, PR 2 of 4)

**What changed**

- New clusters run proxmox-csi's controller on the services cluster, in `pc-<projectId>`, from a new chart template
  (`proxmox-kamaji-cluster` 0.1.7, `templates/csi-controller.yaml`): plugin, attacher, provisioner and resizer, each with
  the Kamaji admin kubeconfig (`admin.svc`) and the gateway config from `<id>-csi-gateway`. The tenant keeps the node
  plugin with the upstream controller at 0 replicas (the chart's top-level `replicaCount`; the `controller.replicaCount`
  the chart set before is no key of the upstream chart) and no config Secret; the resource set carries only the
  `csi-proxmox` namespace. No `csi@pve!<id>` token is minted.
- The create path mints the cluster's gateway credential (`Store.ControllerSecret`) when the portal has
  `PROXCLOUD_CSI_GATEWAY_URL` + `PROXCLOUD_CSI_GATEWAY_CA_FILE`, the compute provider holds the gateway token and the
  workers are the project's. Every storage profile is then a StorageClass; `csiSharedStores` no longer gates them. A
  provider whose pinned `chartVersion` is older than 0.1.7 (`kamaji.ChartHasGatewayCSI`) refuses the create with 503.
- `KamajiReleaseCluster` first revokes the credential and deletes every disk the registry still holds for the cluster
  (`Store.ReleaseCluster`, gateway token), and keeps the marker while PVE refuses one. The cluster's PVE tokens,
  addresses and dataset are released in the same pass even when that step fails.
- Registry-driven billing: `csigw.VolumeRows` (a VOLUME sync provider in the PVE sync) makes each `ready`/`deleting` row a
  VOLUME row of the project (`data.volume.k8sCluster`, the profile of its store, created at the disk's creation). It
  leaves a `creating` row alone for 15 minutes; after that the row turns `ready` if PVE lists its disk and goes if not.
  It closes rows whose disk is gone and takes size and volid from PVE. Disks match by name, so a file store's
  `<vmid>/` directory does not hide one, in the reconcile and in the release. The PVE volume
  sync keeps rows with `k8sCluster`; `VolumeRows` keeps all others. The portal answers 409 to a delete or action on one.
  `CSIDiskQuota` counts the registry, not those rows, so a disk is counted once; other quota checks now see the disks.
- Deployment: proxcloud chart `api.csiGateway` (port, Service with `externalTrafficPolicy: Local`, cert-manager CA and
  leaf certificate, NetworkPolicy admitting the port from `allowedCIDRs` only, the API's other ports unchanged); the
  listener reloads its certificate files. Installer stage 40 turns it on in split mode with the services nodes as the
  sources (`pc_ip_cidrs`). With three mgmt nodes it pins the API to the first one (`pc_node_with_address`), the node
  the gateway URL names.

**Why**

- The upstream chart cannot give its sidecars a kubeconfig, so the controller is our template; the in-cluster
  kubeconfig avoids the tenant API allowlist. Leases and capacity objects stay in the tenant: the scheduler needs the
  capacity objects (the CSIDriver says `storageCapacity`), and the lease names depend on the driver name only (seen on the
  lab), so PR 3 can switch a cluster with one sync.
- The release revokes the credential before it deletes, so nothing can create a disk behind it, and deletes from the
  registry, so no disk of a deleted cluster stays on the store unbilled and with no owner, as the tenant-side controller
  left any PVC still there at delete.
- Two VOLUME providers reconcile one (provider, project, type) set, so each keeps the other's rows instead of archiving
  them; a second row type or service id would have broken pricing rules and the project teardown.
- The gateway port must not be reachable from tenant networks: a Local Service keeps the caller's address, which the
  NetworkPolicy checks. On k3s a call to the node address meets kube-proxy's "loadbalancer IP" rule in `PREROUTING`
  before the svclb pod's hostPort rule, so klipper-lb's MASQUERADE never sees it. Checked on the lab with a test
  Service of the same shape: a services pod arrived as its node's address and was let in, the lab host was refused.
  Local answers only on a node with an API pod, hence the pin with three mgmt nodes; a mgmt VIP would let the API move.
  The CA keeps its key (`rotationPolicy: Never`) because every cluster's Secret holds it.
- The chart gate: a cluster on a chart without the services-side controller would get the tenant controller at 0
  replicas and no controller anywhere, so its PVCs would never bind. 0.1.7, because 0.1.6 is #108's NodeRestriction
  chart.
- A `creating` row whose disk exists is a create whose answer and confirm read were both lost (the name was unused
  before, so the disk is the row's). Left creating, the plugin's retry got 409 forever and the disk was in quota but
  not billed. Matching by exact volid missed file-store disks: the release closed the row and left the disk.
- A release that cannot run its CSI step (a disk in use, a provider without the gateway token) must not keep the
  cluster's PVE tokens and addresses: each part is safe to run again, so the sweep retries the whole release.
- New clusters only; existing ones keep their tenant controller until the migration (PR 3).

**Diagrams updated:** `c2-containers.md`, `c3-components.md`.
## 2026-11-07: Sandbox service ported, not reachable (SB1)

**What changed**

- `internal/cloud/sandbox` ported from the earlier implementation (EE): Sandbox CR rendering under gVisor, per-project
  namespace with ResourceQuota and the tenant label, per-sandbox Cilium egress policy, GPU capacity, exec, logs,
  timeouts, template builds, snapshots and the sync provider. Its unit tests came with it.
- `kamajik8s` gained what the sandbox code and the later `sandbox-proxy` call: `NewInCluster` (service account token
  re-read every minute), `ErrUnreachable` on transport failures, server-side apply / get / delete / merge patch of custom
  and core objects, ResourceQuota, lists across namespaces, nodes, and `exec.go` (WebSocket exec and streamed exec).
- Renames: every EE label and annotation (both of its domains) is now under `proxcloud.io/` (the tenant
  label is `proxcloud.io/tenant`, the one the SB0 guardrail selects), the GPU node label is
  `node-restriction.kubernetes.io/proxcloud-gpu`, the sandbox-init environment is `PROXCLOUD_*`, and the node runtime
  directory is `/opt/proxcloud-sandbox/bin`, mounted at `/.proxcloud`. SB2a's `node-setup` and SB5's `sandbox-init` must
  use the same names.
- The template registry is provider config (`config.sandbox.templateRegistry`), not a constant; empty means no image is
  treated as a private template.
- Provider kind `sandbox` (`externalservice.IsSandbox`, `SandboxConfig`), with the admin API refusing to create one or to
  turn a row into one. `cloud_sandbox.go` (create, delete, actions, live list) is in the project package with
  `Handler.sandboxFor` left nil and no caller. `cloud.TypeSandbox` exists; nothing syncs or bills it.

**Why**

- The plan ports the sandbox code in one piece before anything can reach it, so the later phases change behaviour, not
  vocabulary. The release gate is SB2b (node firewall) plus SB3 (routes, quota, billing, suspend gate): the SB0 spike
  showed a node-level foothold on the sandbox cluster reaches the PVE API, the NAS and the management host, so no tenant
  route and no provider row may exist before those land. Refusing the kind at the admin API keeps an operator from
  creating a row the later phases would then serve.
- A kubelet can set any label on its own Node except `node-restriction.kubernetes.io/` ones (with NodeRestriction on),
  so a placement label outside that prefix lets a compromised node draw other tenants' sandboxes to itself.
- A hard-coded registry host belongs to one operator; each site has its own.
- Checked on the SB0 lab cluster through the ported service from a build-tagged test, with the proxcloud service
  account's token: create to Ready, exec (stdout, stderr, stdin, exit code 7, a missing binary as a 400), pod logs,
  timeout change, the egress guardrail selecting the namespace the service labels (a private address dropped, the
  internet open), delete and the CR gone.

**Review fixes (same PR)**

- What: exec (`Exec` and `ExecStream`) treats a stream that ends without its status frame as an error (it returned
  exit 0); a refused exec upgrade reads the pod and answers 404 (pod gone) or 403 (no `pods/exec`) instead of
  `ErrUnreachable`; a pull secret source that cannot be read (RBAC, API error) is an error for a template build and a
  logged warning for a namespace ensure, not "no source". Comments now name ProxCloud's `pc-`/`pc-db-` namespaces and
  `pc-c-`/`pc-d-` ids and mark the cluster files SB2a adds.
- Why: v4 and v5 always send a status, Success included, so a missing one means konnectivity or the kubelet cut the
  stream and the command's outcome is unknown; an agent would have read a half-run command as success. A 403 or a
  deleted pod logged as an unreachable cluster sends the operator to the network. The lab service account cannot read
  secrets, so custom templates would have failed at image pull with nothing in the log.

**Diagrams updated:** `c3-components.md` (C3e).
## 2026-11-07: NodeRestriction on tenant API servers (PR #108)

**What changed**

- Chart `proxmox-kamaji-cluster` 0.1.6 sets `KamajiControlPlane.spec.admissionControllers` to Kamaji's default list plus
  `NodeRestriction`, from a new chart value `kamajiControlPlane.admissionControllers`. The portal's values do not carry the
  key, so every cluster on 0.1.6 gets the chart default. Existing clusters get it through the usual chart bump: the
  provider's `chartVersion` to 0.1.6, then Bump. `TestChartEnablesNodeRestriction` renders the portal's values through the
  chart and checks the plugin.
- Docs: `docs/managed-k8s.md` section 9 (what a node credential can do with and without it), section 3 (the admin Bump has
  now run on Proxmox); c3 row of the managed Kubernetes create.

**Why**

- Kamaji's default list has no `NodeRestriction`, and the chart did not set one, so every tenant cluster ran without it.
  The SB0 sandbox spike found it (PR #103) and patched its own cluster by hand. Measured on the lab, same cluster before and
  after the Bump: with 0.1.5 a worker's kubelet certificate patched another Node's labels, taints and cordon (200) and read a
  Secret of another namespace by creating a pod bound to itself that mounts it; with 0.1.6 both are refused (`is not allowed
  to modify node`, `can only create mirror pods`, `a mirror pod may not reference secrets`). Root on one worker no longer
  reaches the other nodes' scheduling or the cluster's Secrets through the node identity.
- Kubelets, Cilium, the proxmox-csi node plugin, MetalLB and workloads kept working after the roll, and a worker that joined
  afterwards registered with its group's label and taint, so turning it on for every cluster costs nothing on the workers.

Files: `deploy/charts/proxmox-kamaji-cluster/{Chart.yaml,values.yaml,templates/cluster.yaml}`,
`internal/cloud/kamaji/chart_admission_test.go`, `docs/managed-k8s.md`, `docs/architecture/c4/c3-components.md`.
## 2026-11-07: Delete-now frees a project stranded in deletion

**What changed**

- Delete-now (client `DELETE /project/{id}/now` and operator `DELETE /admin/project/{id}/now`, both
  `project.Service.DeleteNow`) accepts a `DELETE_IN_PROGRESS` project that has no `scheduledForDeletionAt`, and stamps the
  past schedule the deletion job selects by. The next sweep tears it down and removes the row. A `DELETE_IN_PROGRESS`
  project that has a schedule is the sweep's to retry and still answers 400 "Project is deleting".

**Why**

- Before PR #76 the operator's delete-now wrote `DELETE_IN_PROGRESS` alone and ran the teardown in a goroutine. A restart
  or a failed teardown left the row in that status with no schedule, which the sweep never selects. #76 stopped new rows
  getting there and named delete-now as the way out for old ones, but the status machine of PR #84 refuses delete-now from
  `DELETE_IN_PROGRESS`, so an old row had no way out at all. No current path writes that status without a schedule, so the
  exception covers only those rows. Delete-now rather than widening the sweep: the operator decides when a project
  stranded that long is torn down.

**Diagrams updated:** none (no new component or flow).
## 2026-11-07: PR #103 Sandbox cluster spike (SB0)

**What changed**

- New Planned element in C2b: the sandbox cluster, a platform-owned Kamaji cluster built from the cluster chart, with its
  workers in pool `proxcloud-sandbox` on their own vnet, running tenant code under gVisor behind a Cilium egress
  guardrail, with no CSI token and no NAS dataset. Docs only: no code, provider kind or route.
- `docs/managed-sandbox.md` section 0 records the lab spike that shaped it.

**Why**

- The sandbox port (phases SB0 to SB10) needs a cluster where an escape from gVisor reaches as little as possible. The
  spike ran one by hand on PVE 9.2 and measured what the diagram now commits to: exec works through konnectivity alone,
  so the services cluster needs no route into the sandbox vnet; the EE guardrail drops every private destination from a
  sandbox while the internet stays open.
- It also showed what is not there yet and why the element stays Planned: from the worker's own network namespace the PVE
  API, the NAS and the management host are reachable (the per-NIC VM firewall of SB2b is a release gate), Kamaji tenant
  control planes run without the `NodeRestriction` admission plugin (true of every managed cluster today), and Cilium's
  Gateway API does not work with the chart's kube-proxy setup, so TLS for sandbox hostnames ends in `sandbox-proxy`
  itself (D15: Go TLS listener, wildcard Secret issued by cert-manager on the services cluster).
- A review of the spike added three release gates the diagram's Planned element now carries. Without NodeRestriction a
  node credential can create a pod bound to itself that mounts any Secret and then read it, so one worker reads every
  tenant's secrets. Tenant VMs reach the sandbox workers on every port (one VRF holds both, the isolation rules do not
  name the sandbox CIDR, the worker NIC has no VM firewall), and forged Cilium VXLAN packets can skip sandbox ingress
  policy, so the sandbox CIDR must be dropped in both directions. Sandbox traffic reaches the NAS as a node address after
  the exit node's SNAT, which the exports accept. And the guardrail is IPv4 only, so the cluster must be single-stack.
- The bootstrap ISO's store is chosen by the cluster token's ACL (CAPMOX takes the first ISO store the token can see), so
  the sandbox token is granted a node-local store only. That is the trust boundary the C2b row names.

**Diagrams updated:** `c2-containers.md` (C2b).
## 2026-11-07: Acceptance pass: statuses and messages the consoles got wrong

**What changed**

- A Kubernetes cluster reads `READY` when Argo CD still says `Progressing` but the control plane is Ready with an endpoint,
  every node group runs its count of Ready nodes, the Application is Synced, and the one part of it not done is its
  ClusterResourceSet: every HelmChartProxy Ready, read off the management cluster. That
  holds for 30 minutes from the Application's creation; past it a ClusterResourceSet that never applies leaves the cluster
  `PROGRESSING`. `deploy/mgmt-cluster/rbac.yaml` gives the ProxCloud ServiceAccount read on HelmChartProxies and
  ClusterResourceSets; on an existing install re-run the services-cluster step to apply it. Without it the reads are refused
  and Argo's answer stands. The sync also reports the cluster's
  StorageClasses and whether it has ReadWriteMany, and the cluster page says when a claim will stay Pending.
- `LIST_VOLUME_TYPES` marks the provider's default storage profile; the server wizard preselects it.
- Activating a billing profile that has no currency gives it the base currency, an ACTIVE profile already stored without
  one gets it when read (and stored once), and a bill of such a profile reads in the base currency.
- Operator Delete now asks once more before it runs, answers a failure underneath as a 500 instead of 200, and its audit
  event records the flip to `DELETE_IN_PROGRESS`, which tells it from a scheduled deletion.
- The bill page's lines add up to the total: the subtotal is the items before adjustments, tax keeps its sign (credit-note
  bills), and a sub-cent remainder dropped by the cent-rounded total shows as Rounding. The bill DTO (`ToBillDto`) converts
  items and adjustments to the profile's currency at the rate its net and gross use, so every amount on a bill is in one
  currency.
- The refusal on a suspended project says who lifts it: paying the balance, or the operator for an operator's disable.
- The admin Kubernetes and database cluster lists answer a management-cluster error as a 502.
- Consoles: Delete now for operators, Test connection on Kubernetes and database providers, a first-project form for an
  organization member with no project, operator-activated profiles get deposits, and several labels (open bills, sub-cent
  amounts, deleted projects, inherited billing profiles, servers being deleted, SMB passwords, backups on delete).

**Why**

- Argo's health covers the whole Application, and its ClusterResourceSet fails until MetalLB's webhook answers, then waits
  out CAPI's retry backoff: on the lab the Application read `Progressing` 8 minutes past CAPI's `Available`, and the page
  said "Working on it" with every step done. Five lab creates turned Healthy 9.5 to 16 minutes after the Application was
  created, the last change each time the ClusterResourceSet. Argo stays the source for everything else: a broken chart or a
  ClusterResourceSet that never applies is not hidden behind READY for good. Argo 3 no longer keeps per-resource health in
  `app.status.resources`, so the parts are read from the management cluster.
- An operator can activate a profile before its owner saves billing details, which is where the currency came from. Its
  bill list then answered 500.
- An unreachable management cluster answered 200 with no clusters, and a Test connection built on that list would have
  said connected. Since #109 any untyped error answers 500; a cluster error answers 502, the cluster's fault.
- The bill net was converted to the profile's currency but the adjustments were not, so the subtotal (net minus
  adjustments) mixed currencies: EUR at 0.9, items $100 and an adjustment of -$10 printed a subtotal of 91.00, not 90.
- A new project's services are attached by the entry call that runs alongside the pages' first reads, so they read no
  location and showed "No region" until a reload. They read again once that call is done.

**Diagrams updated:** none (no new container, component or relation).
## 2026-11-07: Retype keeps one row; tenant views lose platform identities; named volumes

**What changed**

- A retype marks the volume row moving (`CloudResource.MovingSince`, at most 3 hours). A sync's delete-of-vanished keeps a
  moving row, and the follow then moves it onto the new volid (`ChangeExternalID`). `ChangeExternalID` fails when the row is
  gone instead of deleting the sync's row, and an upsert and a follow of one external id are serialised (advisory lock).
- An upsert that finds a row it did not read first carries the provider's merge (`Repo.Upsert`, `CacheMerger`).
- A move whose status read failed is waited out before the follow reads the disk's slot, and a disk the follow finds at its
  new place answers success.
- The retype's wait, follow and mark clear run on a context the request cannot cancel (bounded by the 3 hours of the mark).
- A retype of a row still marked moving answers 409.
- `providers.Reconcile` leaves a row alone whose `ExternalIDSince` is after its listing, and holds the pass's inserts for
  the next sync when such a row is in scope.
- The serial console proxy sends termproxy's opening line (`<user>:<ticket>`) itself. The action answers no user, and no ticket
  for a serial session. The events tab shows a digest for the task id and `platform` or `operator` for its user; the audit of
  a task run outside the portal keeps the type, node and status only.
- A repeated `ATTACH_PUBLIC_NETWORK` on a server whose public NIC is plugged answers 409.
- Volume create takes a name, kept on the row as `data.volume.label`; an unnamed standalone volume reads as its disk's file
  name instead of its path on the store.

**Why**

- The task poller syncs a project as soon as a move ends, before the retype's follow ran: the sync archived the row, the
  follow deleted the sync's new row and renamed a row that was gone, and the next sync added a third. The bill and history of
  the disk split in two (acceptance pass on the lab). Keeping the row while the portal moves it is what lets the existing
  follow do its work; a failing follow now leaves one row instead of none.
- The ingress cuts a request after 60 s while a disk copy goes on for minutes. On the cut request the wait returned at once,
  and the follow and mark clear failed with it: every sync then kept the old row and added one for the new volid, both
  billed until the mark ran out. A sync lists first and reads the rows last, so a follow landing in between had the row
  archived and the old volid inserted again. And one lost status read made a retype that had worked answer an error.
- The serial session's first line named the platform's PVE token to the tenant, and the events and audit carried the UPID
  and PVE user, which name it too, or an operator's account.
- Rewriting a plugged NIC gives it a new MAC, and the guest loses its public address until a reboot. The API answers other
  repeats ("already attached", "already on storage") with 409.
- PVE names disks itself and has no field for a name, so a tenant's name can only live on the row.
- A tenant whose request was cut may retype again while the copy runs. PVE refuses that retry ("can't lock file"), but its
  follow found the old volid in the slot and cleared the first move's mark, so the sync at the move's end archived the row
  and inserted a new one.

**Diagrams updated:** `c2-containers.md`.

## 2026-11-07: An untyped handler error answers 500

**What changed**

- `httpx.WriteError` writes a response for every non-nil error: a typed `*HTTPError` as before, anything else as a 500
  `internal.error`, with the error logged against the request id and kept out of the body. A nil error still writes
  nothing and returns false.
- The API sets `X-Request-Id` on every response (`exposeRequestID`), which is where `WriteError` reads the id.
- The package helpers that wrote their own 500 after a false return (org, project, sso, affiliate, order, project
  invites) now only call `WriteError`; accepting an invite still answers 404 when the project lookup fails untyped.

**Why**

- About 380 callers wrote an untyped error with `httpx.WriteError(w, err); return`, and about 320 used
  `if httpx.WriteError(w, err) { return }`. For a database or upstream error the first answered 200 with an empty body
  and the second went on to the success write: creating a tax rate with the database down answered
  `200 {"data":null}`, the flavor categories an empty list, and the UI showed success. The admin audit middleware read
  those 200s as successes and recorded the failed mutations.
- The order and project-invite routes sent the raw error text instead, which named the database user and address.
- Fixing it in `WriteError` covers every caller at once and keeps the change to the callers mechanical.

**Diagrams updated:** none; no container or component changed.

## 2026-11-07: Bootstrap ISOs off shared storage (SB-pre, PR #101)

**What changed**

- A Kubernetes cluster's CAPMOX token gets its ISO grant on the Proxmox provider's `isoStorage`, now `local` by default
  (was `nas-templates`). A create answers 409 when that store is shared, takes no ISO images, when the boot store also
  takes ISO images, or when `capmox@pve` lacks `PVEDatastoreAdmin` there (`pve.BootISOProblem`, `CheckBootISOGrant`).
- The kamaji sweep calls a new live-cluster hook, `OnClusterLive`; `KamajiPinBootISO` moves an older cluster's grant to
  the new store (`pve.PinClusterISO`) once no bootstrap ISO is left on the old one.
- Installer: `services.iso_storage` defaults to `local` and preflight refuses a shared one; stage 10 gives the services
  token `capmox@pve!capi` only its boot store and the ISO store, keeps `/storage` on the user, and takes the old
  `/storage` and NAS grants off the token. It then asks PVE (`/access/permissions`) which `iso` stores the token sees and
  fails unless that is the ISO store alone. `make upgrade` now runs stage 10; `make identity-check` runs it with
  `--check` (logins and reads run there too) to show what it would change.
- The move gives an old store back when a node started booting from it during the move, and waits. The user's ISO grant
  is read off the ACL list the way PVE resolves it (`effectiveRoles`: groups, propagate, a deeper entry replacing its
  parents) instead of one exact row.
- Test connection warns about each network store outside `blockedCidrs` and the nodes' management networks (NFS, CIFS,
  GlusterFS, iSCSI portals, an external Ceph's monitors; `StorageDef` carries `server`, `monhost`, `portal`), and when
  the provider's `isoStorage` is unfit (`bootISOWarnings`). `externalservice.PVEBootISOStorage` replaces the project
  package's own reading of `isoStorage`.

**Why**

- A bootstrap ISO holds the node's kubeadm join token, renewed until the node joins. On the NAS any VM whose traffic
  reaches the export can read it and join a node of its own to the cluster, the services cluster included. Drilled on the
  lab with CAPMOX's own go-proxmox calls: a VM with a public NIC mounted `nas-templates` and read the token; with the new
  grant the same ISO went to `local` and nothing reached the NAS.
- CAPMOX v0.9.2 names no store, so go-proxmox takes the first `iso` store in the token's view, and PVE lists stores in
  Perl hash order: the old services token saw three and the pick changed between calls. Pinning one store by ACL is the
  only lever, hence one iso store per token and the check on the boot store.
- Moving an old grant while a node is still booting from the NAS would leave that ISO there for good: CAPMOX deletes it
  only on stores its token still sees. The sweep waits instead, and looks again after the revoke, since a node can start
  booting between the first look and the revoke.
- The services cluster's join ISOs are the most valuable ones, and `make upgrade` did not run stage 10, so an existing
  site kept a services token that saw every iso store. The check makes the rule hold on the site rather than only in the
  ACL list the installer meant to write. Dry-run on the lab: stage 10 would grant `/storage/local-zfs` and
  `/storage/local` to the token and take `/storage` and `/storage/nas-templates` off it; today the token sees `cephfs`,
  `nas-templates` and `local`.
- A false 409 on a group grant, a missed Ceph or iSCSI store, and a shared `isoStorage` that held existing clusters in
  place silently were all review findings on this PR.
- Server seed CDs stay on shared storage, since PVE does not migrate a VM with a node-local CD. They are as safe as the
  store's reach, and a vnet reaches a NAS under a node's address through its NAT, so a node-only export does not stop
  it: the isolation rules do, and the warning says when a store is outside them.

**Diagrams updated:** `c3-components.md`, `c4-code.md`.

## 2026-11-07: CSI gateway and volume registry (K8s-CSI, PR 1 of 4)

**What changed**

- `internal/cloud/csigw`: a listener in `cmd/api` (`PROXCLOUD_CSI_GATEWAY_ADDR`, TLS only, off by default) that answers
  proxmox-csi-plugin v0.22.0's controller as if it were PVE. Thirteen calls are allowed, each with its own check; every
  other path, nextid, VM create, replication, migrate and `/access/ticket` included, answers 403 and writes an audit
  event (`CSI_GATEWAY` / `DENY`).
- Per-cluster credential `csi@proxcloud!<clusterId>` (`csiGatewayCredential`, SHA-256 only), minted and revoked by
  `Store.MintCredential` / `RevokeCredential` for PR 2 to call at cluster create and release.
- `csiVolume`: the gateway's record of the disks it created, keyed provider/store/name and written before PVE is asked,
  so a name is taken once across clusters. `csiTask`: the UPIDs it answered, the only ones a cluster may poll; a finished
  delete, copy or resize lands on its row once.
- `pve.Client.Raw`; `ExternalService.PVECSIGatewayConfig` (`config.csiGatewayTokenId`, `secret.csiGatewaySecret`);
  `project.Handler.CSIDiskQuota` counts registry volumes against `diskGb`.
- Installer: stage 10 creates `csi@pve!gateway` (role `ProxCloudCSI` on `/pool` and `/storage`) in split mode, stage 60
  puts it on the compute provider.

**Why**

- The tenant-side CSI token opens every disk on a store, since PVE checks only `Datastore.Allocate` there, and moving the
  controller out of the tenant is not enough: a tenant still writes the PV that names the disk. A gateway that checks
  ownership is the boundary, and only it holds a PVE token.
- Ownership is a registry row, not a tag or a name prefix, because the plugin's disks carry neither, and nothing a tenant
  controls (volumeHandle, NodeID, providerID, StorageClass) is taken as proof.
- The worker check reads `/cluster/resources` with the portal token: a token without `Pool.Audit` gets no `pool` field
  there (PVE 9.2, lab), and `ProxCloudCSI` stays as it is. The portal token also cannot see `proxcloud-system`.
- Its own port, not `:8080` (public) or `:8081` (`/debug/*` has no auth).

**Review fixes in the same PR**

- The worker list is read on every VM call, not cached for 10 s as the design had it, and the `pc-k8s-<id>` tag is
  checked again on the VM config the gateway reads. Why: PVE gives a freed vmid to the next VM at once, so a cached list
  let a cluster read the config of, attach to and revert another project's VM under its old worker's id for up to 10 s.
  The store list stays cached: stores never change hands.
- Quota check and registry write run under a Postgres advisory lock per project (`Registry.Locked`). Why: concurrent
  creates, copies or resizes each passed on the same usage.
- A resize writes the new size to its row when PVE accepts the call (set back if PVE refuses). Why: the row only moved
  when the cluster polled the task, so a cluster that skipped the poll could grow each disk to the whole quota, and
  billing from the registry would undercount.
- A create or copy whose name PVE already holds without a row is refused (409). A create whose answer is lost asks PVE
  whether the disk exists: yes, the row turns ready; no, it goes; no answer, it stays `creating`. A copy whose answer is
  lost keeps its `creating` row. Why: an older disk with no row (another cluster's, before the gateway) must not be taken
  over or blocked for the migration's adopt step, and a disk must never be left without a row.
- The listener has read, write and idle timeouts, and an unknown cluster id costs the same hash compare as a known one.

**Diagrams updated:** `c2-containers.md`, `c3-components.md`.

## 2026-11-07: Load balancers (HAProxy appliance)

**What changed**

- `LOAD_BALANCER` on a Proxmox provider: customer page, API, sync pass, delete. Each is a VM in the project's pool running
  HAProxy, on a project network and a public network, configured through the guest agent. Members are servers of the
  project; the platform resolves their addresses.
- The VM, disk and address are ordinary SERVER, VOLUME and FLOATING_IP rows; a tenant's direct action on them answers 409.
- `pveCreateServer` split into `pveBuildServer` and its handler, so an appliance goes through the same quota, placement
  and firewall path.
- `PublicIP.BeforeRow`, because the orphan check took an address allocated during a build for a reused vmid.

**Why**

- PVE has no load balancer service, and a tenant needs one address in front of several servers. A VM rather than something
  shared keeps one tenant's traffic and config out of another's way, and lets the existing metering bill it with no new
  price type, which is what removing the inert `load_balancer` type left room for.
- The seed CD route was tried and dropped: PVE wants `Datastore.Allocate` to delete an ISO, so each balancer left a file on
  the store. PVE's own cloud-init drive plus the guest agent leaves nothing and needs no extra privilege.
- Names stay out of the config, and members are named by server, because both are tenant input that ends up in a file root
  reads on a VM with a public address.
- A failed server create now destroys its VM and frees addresses only once PVE confirms the VM is gone (`VMLeftError`
  otherwise), on the shared path, because the read-back after boot could fail with the VM running and hand its address to the
  next tenant.
- One check on the target VM's tag where a request names a VM, because the guard looked only at the row acted on: a tenant's
  disk moved onto the appliance could not be detached and was destroyed with the balancer.
- HAProxy drops to user `haproxy` in a chroot: this config replaces Debian's, whose lines did that, and it faces the public
  network.

**Diagrams updated:** `c2-containers.md`, `c4-code.md`.
## 2026-11-07: Protection survives a rollback; seed CD removal is retried

**What changed**

- A rollback or a restore keeps the VM's protection tags as they were. A live replication job outranks the tag: the sync
  and a read derive the tag again from it, and disable and delete act on a job or an HA resource with no tag.
- Remove protection flags the job first, then drops the tag, then removes the rule and HA.
- An HA-managed VM must be down before a resize, rebuild or holder move goes on: up to 3 minutes, then an error, and HA is
  asked to keep the VM up. A resize reports a failed start, and an HA start that has not landed after a minute.
- A keep-volumes delete waits for pvesr before moving disks to the holder.
- `DeleteSeedVolume` returns an error, overwrites after any failed delete, and tries a shared store from other nodes. A CD
  still holding content leaves a row with only its file name, which the sync retries. A failed attach cleans up the same way.
- Set password with no username goes to the seed's login user. Passwords over 72 bytes answer 400.

**Why**

- PVE puts tags back with the config on a rollback (lab, PVE 9.2), and the job and HA carry on. Billing stopped for live
  protection, disable did nothing, and an older snapshot could revive a closed bill line. Keeping the tags at the rollback covers
  all of these in one place, and deriving them from the job covers a rollback run outside the portal.
- A stop under HA can take the full 120 s of a shutdown, and the old one-minute wait then let the config write and the start go
  to a running VM. The start was lost, and the resize still reported success.
- A reconcile between HA's removal and the job's would add HA back with nothing left to heal it. With the job flagged first it
  no longer counts the job, and with the tag gone it leaves a shared VM alone.
- A CD whose removal failed lost its row and so any retry, with the tenant's user-data still on the store. The kept row has no
  server id because PVE reuses vmids: the next server must not read this seed, nor hold up the retry by having a row.
- bcrypt takes 72 bytes. Longer failed a create after its clone, and a Set password left the old hash for the next rebuild.

**Diagrams updated:** none, no container or component changed.
## 2026-11-07: Tenant clusters get no PVE token by default

**What changed**

- A cluster on a project network gets no proxmox-csi, no CSI token and no tenant-side PVE credential, unless the provider sets
  `config.cluster.csiSharedStores`. Chart 0.1.5 leaves the plugin out when no StorageClass is offered and makes
  `shared-file` the default class.
- The minted CAPMOX token gets `/sdn/zones/localnetwork`, worker node groups count against the project's quota, and a
  revoke treats a missing token as revoked: only PVE's 500 naming it, not any error that says "no such".
- A provider's numeric config keys accept a string of digits. A node group may keep a retired flavor it already runs, and
  moves off one; its quota is counted at the size it really holds, root disk included.

**Why**

- First real run of the minted path. PVE checks only `Datastore.Allocate` on the store to attach or delete a disk, not the VM
  that owns it, and proxmox-csi needs that privilege. A tenant cluster-admin read the token from its own cluster, attached
  another project's PVC to its own worker and read the files. The token's ACLs cannot prevent this, and moving the plugin
  to the management side would not either, since a tenant can create a `PersistentVolume` naming any disk. Off by
  default, opt-in with the cost stated, is the same call as `snatSources`. A store per project would be the real fix.
- Every clone failed without the node bridge grant, because PVE checks the template's NICs. A revoke failed for ever on a
  token already gone, because PVE answers that with a 500. Workers bypassed every quota but GPU.
- Ansible's `{{ x | int }}` reaches the API as a string, which read as 0: a site's `rwx_gib` and `worker_mtu` did nothing
  and a VLAN zone from the installer had no tags. A revoke that took a DNS error for "no such token" would have left the token
  live with its marker gone, and nothing retries after that.
- The setting decides what a cluster is created with. It does not reach an existing cluster's token, so
  `docs/managed-k8s.md` gives the procedure to take one back rather than a new action that only an operator should run.

**Diagrams updated:** `c3-components.md`.
## 2026-11-07: A resume is retried, and brings back only what a suspension paused

**What changed**

- The suspension walk writes `pausedBySuspension` on a VM's `cloudResource` row before pausing it. The resume leg touches marked
  rows only, and clears a mark once it reads the VM as running or stopped on its node. `ResolveVM` reports a failed node read in
  `ClusterResource.StatusErr`, and the walk leaves such a VM to the next pass.
- `CloudSuspender` gains `FinishResumes`. Each `autoSuspensionJob` pass resumes marked VMs in `ENABLED` projects, and enables first a
  project left `DISABLED` under a profile that pays, unless an operator disabled it.
- `ActivationService.Unsuspend`, `SuspensionJob.resume` and the billing callbacks run the walk on `context.WithoutCancel`.
- `finishSuspensions` reads each profile again just before walking it.
- A project move onto what cannot pay skips a provider that has been removed, and answers 503 when a provider that is there cannot
  be read, in place of a 500.
- `DELETE /admin/billing-profile/{id}` uses the client path's `ProjectPaidBy` rule, so a profile paying through its organization is
  refused. `PUT /admin/project/{id}` applies `holdForProfile` to an `ENABLED` or `DISABLED` project whose paying profile changes.
- CI's integration job also runs `cmd/api`, where the walk's tests live, since `billingCloudSuspender` is in `main`.

**Why**

- A failed resume stayed paused for good on an `ACTIVE` profile and an `ENABLED` project, as passes only looked at `SUSPENDED`
  profiles. A pass cannot resume every paused VM instead: PVE has no record of why a VM is paused, the old resume leg already undid
  pauses it did not make, and the walk recorded nothing per VM. The mark goes before the pause because the other order can crash
  into a paused VM nothing knows about, and a mark on a running VM costs one read.
- The mark is on the row, not on the VM's PVE config: a config write is one more PVE call that can fail on a VM being paused, and
  the row already survives a sync because `toDbRecord` writes named fields only. A VM paused by a build older than the mark has
  none, and comes back through **Start**.
- `/cluster/resources` reads running for a paused VM, so one failed node read cleared a mark with no resume and no log line, and on
  a suspend marked a VM someone else had paused. A flag on the result, because the other callers of `ResolveVM` want the fallback.
- A customer who had just paid could be paused again by a pass working from an old list.
- Removing a provider left every move of its projects failing with `internal.error`, and a failed read must stay a refusal: the live
  check is there because a row can lag a start.
- Operators could delete the profile an organization's projects pay through, and move a project onto a profile that cannot pay,
  leaving it `ENABLED` and unrated.

**Diagrams updated:** none.

## 2026-11-07: Database ids take a neutral prefix

**What changed**

- New managed databases get ids of the form `pc-d-<8hex>`. Existing databases keep the id they have.
- A restore's source id may carry either prefix.

**Why**

- The earlier prefix came from the old brand, and it was the last one in use. An id names every object of a database
  (Application, release, engine CR, secrets, Service, its folder in the backup store), so it cannot change on a live database.
  The one place that read the prefix was that restore check, which would have refused a source with the new one.

**Diagrams updated:** none; no container or relationship changed.

## 2026-11-07: One bill per profile and cycle, the month's last hour billed once

**What changed**

- `ChargeBillingResources` runs get-or-create, rating and save in one transaction under the profile lock, the same
  advisory lock payments already hold. The `lockedAt` lease and its retry are gone.
- The admin bill update and delete, and the whole of the bill send, now hold that lock too. The send reads the bill
  again inside it.
- A minute or hour pass on the 1st at 00:00 bills the month that just ended, using that month's metrics. It never opens
  a bill. `monthlyBill` moved from 00:00 to 00:30 so those passes run first.
- The send worked out "last month" from the 1st. On the 31st after a shorter month it landed in the current month.
- `docs/billing.md` has queries to find duplicate bills on an installed site and to delete the empty ones.

**Why**

- `hourlyCharge` and `monthlyCharge` share a cron spec and have different ShedLock names, so they ran at once and both
  inserted a bill. An item first seen on the second bill starts at the cycle start and charges the month again, and both
  bills get invoiced: two OPEN bills in 113 of 200 passes in the review's repro, over-billed in 27 of 40 rounds.
- The lease did not hold, because a retry added a minute to its own clock instead of waiting. A second claimant got the
  same bill and its save replaced the first one's charge. Under a real lock a lease would only refuse the second pass.
- One lock rather than a charge-only one: the send and the admin update replace the same document. A test with a
  separate key lost a closing charge to a racing send within 7 rounds.
- The 00:00 charge opened the new bill with nothing elapsed, so the month's last hour was never billed: a VM running
  21:00 to 01:00 paid for 3 hours of 4. On the old wall clock the same pass would have read the new month's metrics and
  overwritten the month's traffic total.
- Issuing the running bill on the 31st let the next charge open another one that re-billed the month.

**Diagrams updated:** `c4-code.md` (charge rows). No container or relationship changed.

## 2026-11-07: Restore checks volumes and quota; a server delete drops backups last

**What changed**

- Restore compares volumes, not slots. A volume is held by an archive when the archive names its volid and its VOLUME row
  is older than the backup; anything else is refused by name. The boot disk always counts.
- A sync leaves a server's VOLUME rows alone while a restore task runs, and a disk with no row before the restore dates from
  that backup (`dataSince`). A retype keeps the row and records when it took the new volid (`externalIdSince`).
- A failed restore: the rows of the destroyed disks are archived, and the next restore is allowed through and counted by
  what the rows say.
- Restore checks vCPUs, RAM, disk and GPUs against the project's quota, on what it would produce, before stopping the
  server and again after. A snapshot rollback checks vCPUs, RAM and GPUs the same way.
- A server delete removes its backups after protection is off, the volumes have moved and a hard stop has worked, just
  before the destroy, and refuses a VM holding a lock or under a running restore. It lists the backups before its first
  change, so a store that cannot answer refuses with the server untouched.

**Why**

- A disk added after another left landed on the same slot, and PVE gives it the same name as well, so a forced restore
  destroyed it while it was in no archive. The row is the one thing the portal holds that tells the two apart, so it has to
  outlive a restore: PVE cuts the VM's config to `{memory: 128}` meanwhile, and a sync in that window archived every row of
  the server, which also restarted their bills.
- A retype can land on the name of a disk that left, on a row older than the backup, so the row's age said nothing there.
- Resize down, spend the freed quota, restore: the project ended over its limit, and a disk now on another server was
  recreated uncounted. A rollback restores cores and memory too, so it was the same bypass.
- After a failed restore the VM kept billing for destroyed disks, a retry counted them twice, and the NIC check refused the
  retry because the cut-down config has no NICs. A restore killed halfway also leaves its volumes on the storage in no
  config, and the next restore fails on them. The token cannot delete a volume from the storage, but it can list one as a
  detached disk and drop that entry, which frees it, so a failed restore and a retry both do that.
- A refusal from protection, from moving a volume or from a failed stop left the server alive with its backups gone. The
  delete cannot simply go last: PVE lets the token delete an archive only while its VM exists.
- A running restore holds no lock on the config it has cut down, so the lock check alone let a delete remove both archives
  under it. A store that was down refused only after the stop and the volume moves, leaving the server stopped and its data
  on the holder.

## 2026-11-07: Image import goes through the portal

**What changed**

- The portal fetches an image URL and streams it to PVE's upload API. `download-url` is gone from the portal, and
  `ProxCloudPlatform` no longer carries `Sys.AccessNetwork`.
- `pkg/safeurl.Blocked` blocks everything not globally routable. `Check` became `Open`, which hands back the fetch.
- Project images count against `diskGb`. One import at a time per project, and one upload at a time per provider. Room is
  checked on the import store, on the profile's boot storage for the disk, and on the API node's root disk, where pveproxy
  spools an upload. A URL with no stated size is refused unless the operator sets `importUnknownSizeMaxGiB`.
- An import waits for its upload task, whatever happens to its call, before releasing the lock and removing the file.
- A source that sends nothing for a minute, or averages under 2 MiB/s past a two-minute grace, ends the import (409).

**Why**

- The portal checked a URL and then a node fetched it again, following redirects PVE gives no way to turn off. A server
  answering the portal with an image and the node with a 302 reached the node's network, and the portal could not see
  it. With the portal as the only client, the check at connect time covers every address the fetch uses, and the node
  has nothing to fetch.
- The 200 GiB cap held per image with nothing on the total or on concurrency, so a tenant could fill the store.
- The room check on the API node is per upload, so uploads of several projects could each pass it and together fill the
  root disk. A failed poll of the upload task returned with the file still landing, the lock released and nothing to remove it.
- The block list let through ranges that reach no one on the internet but can reach something inside: benchmarking,
  IETF protocol, reserved, NAT64 and 6to4 among them. The SSO fetcher uses the same function, so it gains this too.
- A slow URL held the provider-wide upload lock for as long as the import timeout, an hour, so one tenant could keep other
  projects' imports at 409 at almost no cost. A stall limit alone would not stop a drip, so the source also has to keep up a
  floor: holding the lock now takes really sending the bytes.

**Diagrams updated:** `c3-components.md` (the image import row).
## 2026-11-07: A charge with an unknown outcome blocks new charges until resolved

**What changed**

- The in-flight guard covers every `PENDING` charge of a bill, not only those younger than 24 hours.
- `GET /admin/collect-transactions/{id}/sync` re-checks a charge at the gateway, and
  `POST /admin/collect-transactions/{id}/close` ends one the gateway says did not succeed, or one with no gateway
  reference. Both are in the operator console.
- A gateway answer of cancelled now ends a charge; it used to stay `PENDING`.

**Why**

- Past the scanner's 24 hours the guard let a new charge through while the old one's outcome was still unknown, so a long
  gateway outage could charge a customer twice. Lifting the age limit needed a way to resolve the charge, or the bill
  would stay blocked for good: a lost confirm on a declined card stayed `PENDING` with nothing able to end it.
- A blocked bill still counts for dunning and auto-suspension. Leaving it out of `DueBills` would cover the due-date type
  only (the balance type reads the balance), and a customer whose card needs an action nobody completes would never be
  suspended. A re-check that settles the charge resumes the profile, as any collect does.
## 2026-11-07: Leftover holders stop billing; a late lock release frees nothing

**What changed**

- A VM with no name, no tags, no disk and a config holding only what PVE writes for an empty create is no server: the sync
  neither lists nor bills it. `Service.RemoveBlankVMs` removes it on each full sync, under the holder lock, once it is past 15
  minutes old. A VM that matches on its row but not its config is listed as ever; one whose config cannot be read keeps its row.
- `ShedLock.Unlock` writes only if the row still carries the caller's `lockedBy` and `lockedAt`.
- `RemoveBlankVMs` bounds its pass, as the sync goes through projects one at a time and a hung destroy would hold them all.
  `dropLostCreate` uses the same `blankConfig` test, so a nameless VM holding a NIC or a description stays.

**Why**

- A holder VM is created empty and configured once it is in the pool. The cleanup ran only in the request, so PVE staying away,
  a restart or a failed destroy left a VM billed and shown as a server. The check reads the config, not only the row, because a
  row with no name can be a customer's VM with a data disk. The grace outlives the holder lock's 10 minute ceiling.
- A holder past its lock's ceiling released whatever row was there, freeing the next owner's lock. A later owner's lock now
  survives this. Two holders can still overlap once the first runs past the ceiling: this fixes the release, not the ceiling.

**Diagrams updated:** none.
## 2026-11-07: One bad provider no longer blocks a project; every object-store row is checked

**What changed**

- `POST /admin/service` and the updates check every `ceph-s3` and `rustfs` row whatever its status (`CheckRustFS` is new).
  Turning a row off stays unchecked.
- `POST /admin/service/{id}/object-store/test` tests a stored row with its stored key, as **Test connection** on the
  provider's Connection tab. The Add dialog's button now works for `rustfs` too.
- Bootstrap gives each provider its own bounded attempt. A failure goes in `project.provisionFailures`, retried on the next
  open at most every 5 minutes, and in `externalService.provisionError`, shown on the provider's page. Opening a project
  fails only when it ends up on no provider.

**Why**

- Only a `PUBLIC` `ceph-s3` row was proved, yet bootstrap provisions every non-disabled object store and stopped at the first
  error, so a `PRIVATE` or `rustfs` typo blocked every new project. A row can also go bad after it is stored, so the check
  alone would not be enough. Without the record on the project, a project that had any provider would never get the failed
  one, since a re-entry skips provisioning.

**Then, on the same PR, what a recheck found**

- A failed attempt is recorded on the provider under its own short context. The attempt's had often just expired, so a hung
  store, the likeliest failure, never reached the provider's page.
- A project on no provider gets an error on every open, not only the first. Inside the retry window it looked fine and was not.
- The admin API's project answer carries `provision_failures`, because a partial provision answers 200.
- Stage 60 checks a `rustfs` store from the API and shows the reason, as it does for Ceph. The task that registers it is
  `no_log`, so a refused row used to abort the install with the reason hidden.

**Diagrams updated:** none; no container or relationship changed.

## 2026-11-07: One table holds a project's status changes; a member cannot lift a suspension

**What changed**

- `internal/platform/project/status.go` holds every allowed status change. The client service, the client handler, the admin
  routes and the billing suspender all ask it, and writes are conditional on the status they read. `DELETED` and
  `DELETE_IN_PROGRESS` refuse every action.
- Cancelling a deletion needs `SCHEDULED_FOR_DELETION` and restores the status kept on the doc in `statusBeforeDeletion`.
- `POST /project/{id}/billing/{bp}` and `POST /project/{id}/init` no longer enable a project. A billing resume leaves a project
  an operator disabled (`disabledByOperator`).

**Why**

- Enabling was reachable from each path on its own terms: a cancel with nothing scheduled, a profile change, opening a project
  with no service yet. Each could lift a billing or operator suspension, and each could overwrite `DELETE_IN_PROGRESS`, which
  drops the project out of the sweep mid-teardown. A rule per handler is what let them differ.
- The write is conditional because the deletion sweep moves a project between a handler's read and its write.

**Then, on the same PR, what a recheck found**

- `Repo.Save` no longer writes `status`, `scheduledForDeletionAt`, `statusBeforeDeletion` or `disabledByOperator`. Only the
  conditional writes do: `SaveIfStatus`, `EnableIfDisabled` and `ApplyBillingSuspension`. Admin project update and quota write
  their own fields, where they replaced the whole doc.
- `pgdoc.SetFieldsOne` and `DeleteOne` lock the row they select. Without it a write queued behind another rechecked only the id,
  so two conditional writes could both win. The test that races a suspension against a member's schedule found this.
- A `DISABLED` project refuses what adds usage (`errProjectDisabled`, 409): every create, an upload, new or rotated S3 keys, and
  every action outside `allowedWhileDisabled`. Reads, stop and delete stay open.
- Moving a project to a `NEW` profile, by profile or by organization, is refused while something would keep running.
- A billing profile's suspend, resume and activation apply only to the projects it pays for (`AllByBillingProfile`, `PaidBy`).
- Opening a project lifts a `DISABLED` that nothing holds any more: not an operator's, and billing allows it. Activation lifts a
  provisioned project as well.

**Why**

- `Save` ran from a read that could be minutes old: a bootstrap waiting on a provider put back the status from before a member's
  delete-now, and the project dropped out of the sweep. Conditional writes on the few status paths do not help while a generic
  write can overwrite them, so the generic write must not hold the field at all.
- Metering, the sync and rating cover only `ENABLED` projects, so anything created or started in a `DISABLED` one ran free.
- Refusing the profile move, rather than pausing through the suspender, because the move is the tenant's own action and
  activation has no leg that resumes VMs. A refusal has no partial failure and tells them what to do.

**Then, on the same PR, what a second recheck found**

- `ActivationService.Suspend` and `SuspensionJob.suspend` save `SUSPENDED` before the cloud walk. `SuspensionJob.ExecuteDunning`
  starts by walking every `SUSPENDED` profile again (`finishSuspensions`), before the check that dunning is on. The walk skips what
  is already down. When a walk ends and the profile reads `ACTIVE`, the resume leg runs once more.
- A process already `SUSPENDED` on an `ACTIVE` profile no longer stops dunning: it is a suspend whose profile save failed, and the
  next pass carries on from it.
- The client's `DELETE /billing-profile/{id}` refuses a `SUSPENDED` profile, a negative balance, or one still paying for a project.
- `holdForProfile` takes "no profile" as well as a `NEW` one, covers every row type billing rates (`billableRows`) and a `DISABLED`
  project too, and does nothing when billing is unconfigured.
- `KeepServerVolumes`, `RebuildServer`, `ResizeServer` and `RestoreServerBackup` test `PoweredOn` before changing a VM: a paused VM
  reads `paused`, so they skipped the stop. `START` on a paused VM resumes it.

**Why**

- With the walk first, a member opening a project during it saw `DISABLED` on an `ACTIVE` profile and lifted it, and the suspension
  was lost for good. Saving first closes that, and leaves the failure cases to choose between. `ACTIVE` with projects down and
  nothing retrying is the one to rule out, so a failed save touches nothing and a failed walk stands as `SUSPENDED`.
- The pass is level-triggered rather than a retry marker. A marker only knows what a walk reported, and it would miss a crash, a
  VM whose row appeared after the walk, and a lift racing the save. The price: an operator's enable under a suspended profile lasts
  until the next pass, because nothing tells it from a missed project.
- A suspended project could get out by deleting the profile, since `updateOrganization` skips its check when there is none. An org
  with no profile was skipped too, and left a running project `ENABLED` and unrated.
- Billing unconfigured leaves every profile `NEW`, so the hold refused or disabled every move on a portal that bills nothing.
- Buckets and volumes were not in the check, so a tenant could park storage on a `NEW` profile, `DISABLED` and unrated, with its S3
  keys still working against the store.
## 2026-11-07: Cluster ids take a neutral prefix

**What changed**

- New Managed Kubernetes clusters get ids of the form `pc-c-<8hex>`. Existing clusters keep the id they have.

**Why**

- The earlier prefix came from the old brand. An id names every object of a cluster (Application, release, CAPI Cluster,
  TenantControlPlane, secrets, PVE tokens, share dataset, DNS), so it cannot change on a live cluster, and nothing read the
  prefix, so both forms can live side by side.

**Diagrams updated:** none; no container or relationship changed.

## 2026-11-07: Project teardown removes its services-cluster namespaces

**What changed**

- Teardown deletes the project's `pc-<id>` and `pc-db-<id>` namespaces once nothing is pending and no Application of the
  project is left, also when the project never had a cluster or a database.

**Why**

- Bootstrap makes both namespaces up front, and the orphan sweep only collects one on a pass that reaped something, so a
  project that never used them left two empty namespaces behind for good.

**Diagrams updated:** none; no container or relationship changed.

## 2026-11-07: A server's name is checked against PVE's rule

**What changed**

- Create, rename and image-from-server check the name with `pve.ValidVMName`, PVE's `dns-name` format plus a DNS name's
  length limits, and answer 400 with what to fix. The create and rename forms apply the same rule as you type.

**Why**

- PVE refuses anything else with a field error, which the API now hides on a 502, so a name with a space read "compute
  backend is unavailable". Only the API and the client can say what is wrong with it.

**Diagrams updated:** none.
## 2026-11-07: Installer re-runs keep operator settings, split mode passes preflight

**What changed**

- Stage 60 on an existing Proxmox provider keeps its storage profiles, default profile and confirmed classes, and only
  adds what was newly detected. A value in the site's group_vars still wins.
- Stage 60 registers the chart versions of the checkout instead of pins in `versions.yml`.
- Preflight accepts `mode: split` and checks its settings. `object_store.mode` must be `vm` or `truenas-app` there.
- Stage 10 requires the CAPI and CSI token secrets in split mode, and takes them from the vault when the tokens exist.

**Why**

- `make upgrade` runs stage 60, and each run replaced those fields with fresh detection. A class confirmed in the admin
  console was lost, and Ceph added to a Standard cluster moved the default profile, so new VMs changed storage with no
  one asking.
- Stage 50 pushes the charts of the checkout. The pin had fallen behind, so a clean split install would register a
  chart version that is not in its registry.
- Preflight still refused split mode with a message from before it existed, so the documented command could not start.

**Diagrams updated:** none; no container or relationship changed.
## 2026-11-07: Protected servers on shared storage

**What changed**

- `ProtectableDisks` takes disks that are all on shared storage as well as all on ZFS. Such a server gets the HA resource alone:
  no replication job, no node-affinity rule, `mode: shared` on its state, and no `server_protection` bill line. A disk that
  would not follow it (`refuseUnreplicable`) is refused either way.

**Why**

- On a Full-tier site every server sits on Ceph, so Protected could not be sold there at all, and HA needs nothing from the
  replication machinery when every node already reaches the disks. There is no replica to bill. Whether to charge for HA
  on shared storage is an operator decision still to be made.

**Diagrams updated:** `c3-components.md` (Replication and HA row).

## 2026-11-07: A node that is down loses no rows

**What changed**

- `Client.ClusterResources` marks VM rows of a node that is not online. `providers.UnreadKeeper` is a new optional provider
  capability: Reconcile keeps a cached row whose object is listed but cannot be read. The server, volume and image sync
  providers implement it. A server on a down node reads `UNKNOWN`, with all else unchanged.
- Power actions on a down node's VM and `pve.IsNodeUnreachable` errors answer 409. `VnetInUse` and `SecurityGroupInUse` refuse
  while a VM of the project cannot be read. A template copy on a down node is not offered.

**Why**

- A node loss drill on Ceph: PVE drops the name of a dead node's VMs after about five minutes, and the sync took a VM with no
  name for one that is not there yet. Servers, volumes and images were archived as deleted while the data sat safely on RBD,
  then came back as new resources when the node returned. Until then the portal said `ACTIVE` and billed a dead VM, a full
  sync wiped its addresses, one unreadable VM stopped the volume sync of its whole project, and a stop answered 200.
- The node is the only thing that knows, so one check where the list is read covers every caller.

**Diagrams updated:** `c3-components.md` (Reconcile row).
## 2026-11-07: Provider actions are audited; a 502 hides its cause from tenants

**What changed**

- Share, managed Kubernetes, managed database and bucket settings actions write an audit event on success, in one place in
  `cloudAction` through `cloudResourceAudit`. Plain reads do not. Taking a kubeconfig or a database's connection info does.
- About 30 sites in `internal/platform/project` stopped returning a raw upstream error on a 502. What the tenant can act on
  stays: a `ConflictError` is a 409 with its text, a full storage is a 409, and PVE's 400 on a firewall rule names the field.

**Why**

- Who changed a bucket policy or took a kubeconfig could not be traced, unlike a DNS record. A wrapper at the dispatch covers
  every action, including those added later.
- Raw errors carried the API's address, and on a proxied call a node's. Some user-facing refusals in `internal/cloud/pve`
  were plain errors relying on that passthrough, so they became `ConflictError`. A test scans the package for new raw sites.

**Diagrams updated:** none.
## 2026-11-07: The console proves a ceph-s3 row before storing it

**What changed**

- `POST /admin/service` and the field-set PUTs run `CheckCephS3` on a `PUBLIC` `ceph-s3` row, for an update only when its
  status, endpoints, region or keys changed. A failed check is a 400 and nothing is stored.
- The Add dialog has a **Test connection** button for `ceph-s3`, calling `POST /admin/service/object-store/test`.

**Why**

- The installer checked before registering, and the console did not. A form typo stored a `PUBLIC` row, which blocks the
  provisioning of every new project. The check sits in the API so that every console path gets it. A write that leaves the
  connection alone skips it, or an RGW outage would stop an operator from turning the service off.

**Diagrams updated:** none.

## 2026-11-07: A broken NAS no longer blocks an address no export lists

**What changed**

- The address release guard takes only what `shareNetworks` can put on an export: public addresses and cluster addresses
  on a shared worker pool. Both now read the same `onExport` rule.

**Why**

- Every cluster address went through the guard, including one on a project network, which the subnet covers. A broken or
  disabled TrueNAS on the project then blocked the release of a cluster with no dataset, against what `docs/managed-k8s.md`
  promises. Addresses an export can list still fail closed, because releasing one would let another tenant inherit access.

**Diagrams updated:** none.
## 2026-11-07: Holders survive a lost answer from PVE

**What changed**

- `KeepServerVolumes` keeps the holder lock until it expires when a move may still be running, the same doubt the carrier
  path already acted on. `taskRefused` is the one rule for telling a refusal from a lost answer.
- `newHolder` on a create POST with no answer removes the VM only if it is in the project's pool and as blank as the create
  leaves it.
- A VOLUME pass looks for a holder on the other nodes before calling it gone. A node that cannot answer fails the pass.

**Why**

- The lock was released with the move possibly running, so a later `dropEmptyHolder` could see the holder empty and destroy
  it as the disk landed. A disk lost that way is customer data, and blocking volume changes in one project for 10 minutes is
  a small price. Only a lost answer gets there.
- The cleanup defer sat after the POST's error check, so a lost answer left an untagged VM in the project pool, billed as a
  server. NextID is racy, so the vmid alone does not make the VM ours: a name, a tag or a disk means it is someone else's.
- `/cluster/resources` names the old node for a moment during a holder's migrate. Skipping that holder archived its volume
  rows until the next sync, up to 15 minutes hidden and unbilled. Keeping rows of every skipped holder instead would have
  kept the phantom carrier rows that the same reconcile exists to remove, so the pass tells moved from gone.

**Diagrams updated:** none (no new component or flow).
## 2026-11-07: Admin delete-now goes through the deletion job

**What changed**

- `DELETE /admin/project/{id}/now` sets the same flag as the client's delete-now, `DELETE_IN_PROGRESS` with a past schedule,
  and returns. The goroutine in `cmd/api` is gone; the deletion job is the one thing that runs `TeardownProject`. The job's
  lock now holds for 30 minutes instead of 1.
- Both cancels refuse a `DELETED` project.

**Why**

- The sweep selects on `scheduledForDeletionAt`, and the admin path set none. A pod restart, an early return from the
  teardown or a failed final save left the project `DELETE_IN_PROGRESS` forever. Stamping the schedule alone would have left
  the goroutine and the sweep tearing down the same project at once, so there is now one runner, and a lock shorter than a
  teardown no longer starts a second one. A project already stuck that way is freed by calling delete-now again.
- A cancel of a `DELETED` project flipped it to `ENABLED` with its cloud resources gone.

**Diagrams updated:** `c4-code.md` (teardown sequence).

## 2026-11-07: Customer image import (P5-11)

**What changed**

- `POST /project/{id}/cloud` `IMAGE {url, ...}`: the portal probes the URL (`pkg/safeurl`, the guard that was private to
  SSO), a node downloads it to `importStorage`, `import-from` builds a template in the project pool. Import dialog on the
  Images page. `ProxCloudPlatform` adds `Sys.AccessNetwork`; the token gets `PVEDatastoreAdmin` on the import store alone.

**Why**

- Tenants could only make images from their own servers. A node fetches the URL from the management network, so the URL
  is the attack surface: the probe refuses non-public addresses on the whole redirect chain and the portal hands the node
  the final URL. A node resolves the name again, so raw images are not accepted and the download goes through PVE's
  untrusted-image check. `Datastore.Allocate` to delete the download is confined to one store, so the token cannot delete
  other volumes.

**Diagrams updated:** `c3-components.md` (new row).
## 2026-11-07: DNS zones cannot overlap across owners; a failed teardown retries

**What changed**

- `powerdns.Service.Create` refuses a name equal to, above or below anything the project does not own, the name server
  hosts included, and a public suffix. It looks again after the create and removes its zone on an overlap.
- `TeardownProject` keeps a project `DELETE_IN_PROGRESS` while a leg asks for a re-run (DNS zones, shares, Proxmox, ceph-s3
  credentials, managed-service remnants), so the deletion job retries. It was marked `DELETED` regardless, and nothing
  looks at that status again.
- Cloud creates and actions refuse a project on its way out, for every provider.
- Tenant errors from a failed DNS or file server no longer carry the raw client error. Record writes are audited with the
  record's name, type and content.

**Why**

- PowerDNS answers from the longest matching zone with no delegation step, so a child zone took over names of a zone it
  did not own, including an operator's. Verified against the lab server through two projects.
- A zone left on the server after a failed teardown kept answering for the former tenant's domain and held its name.
- The raw error named the DNS server's internal address, which tenants must not learn.

**Diagrams updated:** none; the containers and relations are the same.
## 2026-11-07: Holder use is serialised, a carrier is left alone

**What changed**

- A cross-node attach carries the disk on a holder tagged `pc-carrier`, which the regular holder lookup skips. Its
  cleanup runs only once the move is known to have stopped or PVE refused it. Otherwise the empty carrier stays until
  project teardown.
- Creating a detached volume, keeping a server's volumes, attaching and deleting a volume take a per-project lock
  (`ShedLock.Wait`, PostgreSQL). `holderMu` is gone, and `lockShareAccess` uses the same `Wait`.
- A node where the volume's storage is not active is no attach target, and an attach to one is 409.
- `VolumeSyncProvider.ListReadable` skips a VM it cannot read, for callers that only add rows. `List` skips only a holder
  that is gone. A move to another server now ends with a reconcile.
- `newHolder` removes its VM if it fails before the tags are on.

**Why**

- The destroy behind `dropEmptyHolder` takes every disk on the VM when it runs, and the source no longer names a disk
  that has moved. A cleanup racing a running move, or another operation adding a disk, could lose a customer's volume
  for good. A vmid is a cheap price against that.
- A process mutex cannot serialise replicas, and it covered only the lookup.
- An untagged VM in a pool counts as a server, so a failed create left a billed row.
- Retrying a target that could never work moved the disk off its server and answered 502.
- A deleted VM still listed, or a node that is down, failed the one read after an attach and left the volume without a
  row until the next good sync. A sync during the carry could leave a row naming the carrier's disk.

**Diagrams updated:** `c2-containers.md` (attach rule), `c3-components.md` (holder row).
## 2026-11-07: Share exports can keep a site's NAT addresses

**What changed**

- TrueNAS providers take `config.snatSources`, single host addresses, off by default. `truenas.Service` adds them to
  every export it writes or compares, so tenant shares and Kubernetes RWX datasets both keep them through create, sync
  and address release. An empty list takes them off at the next sync. The operator console edits the setting with the
  isolation cost in its help text, and the customer console tells a share's owner when it applies.
- Share rows now carry `updatedAt`, and a stored row without one takes sync updates instead of being refused.

**Why**

- An export lists a project's own addresses. Behind a NAT the NAS sees the NAT's address instead, so the mount failed, and an
  address added by hand was removed by sync, which left mounted pods with `Stale file handle`. A site can now say so
  explicitly. The address is shared by every tenant behind the NAT, so the setting gives up isolation between them on that NAS.
  That is why it is off by default, takes hosts only, and is stated plainly wherever it is set.
- Share rows were written without `updatedAt`, and the sync's optimistic guard refused every update to them. Their
  addresses and `usedBytes` stayed as created, so a share priced on `size_gb` billed its usage at creation.

**Diagrams updated:** `c3-components.md` (TrueNAS client row).

## 2026-11-07: Server backups (P5-3)

**What changed**

- `pve/backup.go` + `project/backup_pve.go`: LIST/CREATE/RESTORE/DELETE_BACKUP on a server, on vzdump to the provider's
  `backupStorage` (NFS, CephFS or PBS). Backups tab in the customer console. `ProxCloudPlatform` adds `VM.Backup`.

**Why**

- Snapshots do not survive a disk or node failure. The ownership proof is a project stamp in the archive's notes, read
  back from PVE on every action, because the store is shared and tenants never reach PVE, so the portal needs no table
  of its own that could drift from the store. Backups go with their server because the token can see and delete an
  archive only through `VM.Backup` on its VM, and an ACL on `/vms` would break the rule that the token only sees pool VMs.

**Diagrams updated:** `c3-components.md` (PVE service).
## 2026-11-07: Protection billed from its first sync

**What changed**

- The first read that sees a first sync done stamps a `pc-p-<unix>` tag, before HA is added. The row carries it as
  `protection.since`, and each protection is its own `server_protection` bill line starting there. A row with no stamp
  has no line. The next read stamps a server protected before this change.

**Why**

- A bill item's first watermark is the resource's creation, so protecting an old server charged the add-on back to the
  server's creation or the start of the cycle, and a disable then enable charged the gap between them. Stamping at the
  enable would still charge the first sync, 73 hours after a three-day one, while the VM has nothing to fail over to. PVE's
  `last_sync` is no use: it is when the sync began (seen on the lab).

**Diagrams updated:** none, no container or component changed.

## 2026-11-07: Grant-blocked IaaS flows run on a real cluster

**What changed**

- A create password always goes through a seed, and a login user (`adminUser`) is rendered by the API from the bcrypt
  hash. The wizard no longer sends the password as plain text user-data, and a typed user-data is no longer dropped.
- A removed seed CD is overwritten with an empty one when the token may not delete it.
- A replication job PVE is still removing no longer counts as protection. Deleting a protected server, or the project
  holding one, waits for pvesr to remove the replica before destroying the VM. A seed CD on node-local storage refuses
  protection. A resize or rebuild of an HA-managed server waits for it to be down first. Test connection names
  `Sys.Console` and `VM.Replicate`.

**Why**

- With the privileges in place, each flow ran for the first time through a portal. Remove protection put HA straight
  back on the VM. PVE wants `Datastore.Allocate` to delete an ISO and the error was ignored, so every seed CD stayed
  forever with its user-data. A password-only server refused that password over ssh. The wizard's login user put the
  password in clear on a CD that another tenant's VM could read from a NAS export covering a subnet. Deleting a
  protected server left its disks on the replica node for good: PVE drops the job with the VM, so nothing removed them.
  A resize left a protected server off: HA took the start request before it had finished the stop.

**Diagrams updated:** none, no container or component changed.

## 2026-11-07: Server snapshots billed (MET-G9)

**What changed**

- The full sync and portal actions stamp `server.snapshots {items, diskGb}` on the SERVER row; the minute sampler
  carries it. `ServerProvider` turns each snapshot into a `server_snapshot` billing resource with the snapshot's own
  start time, priced by a new seed rule. `stampResourceValues` keeps a start time a provider set.

**Why**

- Snapshots hold space on the operator's storage and were free. Proxmox reports no per-snapshot usage on any backend
  (a volume's `used` excludes its snapshots), so the metered size is the provisioned disks: an upper-bound proxy with a
  placeholder rate, until a node-side read justifies real usage. One line per snapshot because a bill item's first
  watermark is the resource's start: a single line per server would back-charge a new snapshot to the server's creation.

**Diagrams updated:** none (the metering flow is unchanged, one more billing resource on the SERVER row).
## 2026-11-07: Split mode keeps the portal's SDN rights

**What changed**

- `mode: split` also grants `ProxCloudPlatform` on `/sdn/zones` to the portal token. Test connection reads `/sdn/zones`
  as well as `/sdn`.

**Why**

- An ACL on a path replaces what its parent passes down. The mint grant alone took `SDN.*` away from the portal, so on
  a split site no tenant network could be created. The lab showed it as soon as the grants were applied. No diagram
  shows ACLs.

**Diagrams updated:** none.

## 2026-11-07: Object store connection checked at registration, public buckets always closable

**What changed**

- New `POST /admin/service/object-store/test`: the API checks a ceph-s3 endpoint and admin key without storing them.
  Installer preflight requires the `ceph-rgw` values, stage 60 calls the test before it writes, updates the row's
  endpoint and key on a re-run, and registers `object_store.region` as the provider's region.
- A bucket's website state now also reads its public-read statement. Disable website removes that statement before it
  touches the website config, and making a bucket private removes it too.

**Why**

- A wrong endpoint or key stored as a PUBLIC provider made every new project fail its bootstrap, after a green install,
  and a re-run skipped the row. Checking from the API tests the network path the running platform will use. The region
  shown to tenants was the Proxmox region name, which RGW rejects as a location constraint.
- The statement publishes objects on the S3 endpoint whether or not the gateway has its website API. A gateway answering
  405, or a provider with no website endpoint, left tenants with a public bucket and no control that closed it.

**Diagrams updated:** none; no container or relationship changed.
## 2026-11-07: Money paths: bill writers under the credit lock, unknown outcomes stay PENDING, unpaid upfront contracts held

**What changed**

- A recorded manual payment and a card charge settling on a bill now hold the profile's credit lock, like paying with
  credits and issuing a bill. A charge the bill already holds changes nothing, and one succeeding on a bill paid some
  other way becomes credit.
- The transaction scanner closes a transaction only when the gateway answers it has no such intent. Any other error
  leaves it `PENDING` with the reason, re-checked until it leaves the 24 hour window.
- An upfront savings contract with no deposit and no operator on record never discounts. Such contracts that are `ACTIVE`
  move to `PENDING_PAYMENT` at API start, and a new operator action records a payment taken outside the portal.

**Why**

- Each bill writer replaces the whole bill it read, so concurrent payments overwrote each other: a race test of 16
  payments of 5 kept 50 of the 80 on the bill. A scanner marking a deposit `FAILED` on a network error needed a manual
  repair if the money had moved, since `FAILED` is terminal, and it could also overwrite a settle that won meanwhile.
  Upfront contracts bought before payments were enforced discounted every bill for money nobody paid.

**Diagrams updated:** none, no container or component changed.
## 2026-11-07: A cluster's addresses and dataset follow the share access rule

**What changed**

- Share exports list a cluster's addresses only on a shared worker pool. A cluster on a project network is covered by
  the subnet. Releasing a cluster's addresses goes through the export guard like a public address.
- Network delete refuses while a live cluster holds addresses on the network, and drops what a deleted cluster left.
- The marker secret is written before a create takes anything, and a failed create releases everything at once. If that
  fails, the sweep retries.
- The release reads the dataset's NAS from the share row instead of scanning every provider, and a failed provider read
  is an error, not "provider gone".
- Chart 0.1.4: `shared-file` PVC directories are named after the PV and are mode `0777`.

**Why**

- Lab drill: deleting a network put the cluster's /32s on the export, where they stayed after the CIDR was free for
  another tenant to take, and the NAS, which refuses a /32 inside a listed subnet, failed every share create and
  refresh on such a project before that. Tokens and datasets of a failed create had no record that could release them.
  A PVC directory named after the PVC handed an old PVC's data, and its pending delete, to a new PVC of the same name.

**Diagrams updated**: none: no container or component changes.

## 2026-11-07: Admin hmac key secrets encrypted at rest, old NFS exports squash root

**What changed**

- `hmac_keys.secretKey` is stored encrypted with the data-at-rest key. Every writer seals it, the SigV4 and MCP lookup
  opens it, and rows in plain text are converted at API start. Creating a key still returns its secret once.
- The share reconcile treats an NFS export with `maproot` as drifted: it opens the top directory and clears `maproot`.

**Why**

- A database read handed over every Admin API credential in the clear. SigV4 has to get the secret back, so a hash like
  the one client tokens use cannot work. A key changed without re-sealing fails closed: the stored text does not start
  working as the secret.
- Root squash only covered new shares, so the oldest ones, with the most data, kept giving a client's root full access
  on the NAS. The top directory opens because otherwise a squashed client could not write to a root-owned dataset at all.
  It is not recursive, so files root wrote before stay owned by root, which `docs/cloud-integration.md` tells operators.

**Diagrams updated:** none, no container or component changed.

## 2026-11-07: Shared block on a TrueNAS LUN checked (P8-4, part)

**What changed**

- Shared LVM on a TrueNAS iSCSI LUN ran as a storage profile: documented as a site setup, marked Implemented. A failed
  volume action now refreshes the project's volume rows.

**Why**

- It needed no code, only proof: detection, profile checks, cross-node clone, live migration and cross-node attach all
  held. A failed attach had left a stale row naming a disk that had moved to a holder, so the retry failed until the
  next sync. The storage plugin, multipath, LINSTOR and democratic-csi remain Planned.

**Diagrams updated:** `c2-containers.md` (storage table).

## 2026-11-07: Tenant DNS zones on PowerDNS (P8-3)

**What changed**

- New provider kind `powerdns` and package `internal/cloud/powerdns`: tenants create zones and edit records in the
  customer console (`DNS_ZONE` rows, `LIST_RECORDS`, `SET_RECORD`, `DELETE_RECORD`). The zone's `account` field names
  the owning project. The sync reconciles rows, and project teardown deletes zones.

**Why**

- DNS was a gap against the earlier cloud backend. A separate provider keeps the DNS server optional and out of the PVE
  path, the same shape as TrueNAS shares. The account field is the one ownership proof, since zone names are global on
  the server.
- The PVE SDN DNS plugin stays Planned: wiring it means changing the shared EVPN zone, and its value depends on IPAM
  records this platform does not create today.

**Diagrams updated:** `c1-context.md` (new external system).

## 2026-11-07: Seeds stay with their project, a retype keeps its row

**What changed**

- A seed is looked up by service, project and vmid. The sync drops seeds whose VM is gone or whose vmid now belongs to
  another project.
- A volume retype repoints the row at the new volid (`cloud.Repo.ChangeExternalID`) instead of archiving it.
- `POST /admin-api/v1/users` without a `sub` makes the Keycloak login, or answers 400 with no service account.

**Why**

- PVE reuses vmids, and a seed holds user-data, so a stale seed could reach another tenant's VM on its next reseed.
- A bill is keyed on the row id, and the same disk showed as deleted next to a new one after a change of type.
- A generated `sub` matched no login, so the created user could never sign in.
- Keycloak calls tenant-chosen SSO URLs out of the API's reach, and DNS can change after the check at save time, so
  the egress policy is now a documented install requirement rather than something the code claims to cover.

**Diagrams updated**: none: no container or component changes.

## 2026-11-07: Money paths: upfront contracts are paid for, credit has one writer per profile

**What changed**

- Upfront savings contracts start `PENDING_PAYMENT` with a server-computed `upfrontAmount`. Only a deposit bound to the
  contract at `AddFunds` activates it, and only `ACTIVE` contracts discount a bill.
- `Repo.WithProfileLock`: pay-from-credit, bill issue and refund read and write credit in one transaction under a
  per-profile advisory lock.
- A deposit's credit has the transaction's id, and the scanner re-drives a deposit stuck `PROCESSING`.
- Bank transfers leave `PENDING` once, through a conditional update.
- A refund refuses a credit partly spent or a contract still running.

**Why**

- A contract was `ACTIVE` at create with no payment, and upfront means usage up to the commitment is free, so a tenant
  got that usage for nothing. Any deposit naming any contract id activated it, whatever the amount or owner.
- Credit was read, checked and replaced with no lock, so two concurrent payers both spent the same balance.
- An advisory lock rather than a row lock: the balance is many rows, and a lock on one profile row would tie the
  money paths to that row existing.
- The settle released its claim on any error after minting, so a retry minted again. A primary key is the one guard that
  also covers a crash between the two writes.

**Diagrams updated**: none: no container or component changes.

## 2026-11-07: Kubernetes RWX on the Standard tier (P7-9)

**What changed**

- With `config.cluster.rwxGiB` set, a new tenant cluster gets one NAS dataset with a `refquota`, the `shared-file`
  StorageClass and csi-driver-nfs, installed by CAAPH. The dataset is an ordinary share of the project named
  `k8s-<clusterId>`, and goes with the cluster. Chart 0.1.3.
- A cluster gets a marker secret, and the orphan sweep keys on it instead of the cloud secret.

**Why**

- proxmox-csi and zfspool are RWO only, and the storage plan puts RWX on the NAS for Standard sites. Using the share
  product means the dataset bills, counts against the share quota and follows the project's addresses with no second
  code path. Full-tier CephFS remains to be built.
- CAPMOX takes ownership of the cloud secret, so it is garbage-collected with the `ProxmoxCluster`. The sweep never saw
  a finished cascade: addresses and minted tokens of a deleted cluster were never released. Found deleting a real one.

**Diagrams updated:** `c2-containers.md` (storage table).

## 2026-11-07: Full tier run on a real Ceph cluster

**What changed**

- A detached volume on shared storage attaches to a server on any node (`carryToNode`): a new holder VM takes the disk,
  migrates offline, and the disk is reassigned on the target's node. `LIST_ATTACH_TARGETS` lists every server of the
  project for such a volume. Local disks keep the same-node rule.
- The stale cloud-init guard on migrate skips shared storage.
- RGW static websites are offered only when `s3WebsiteEndpoint` is set. A gateway without `rgw_enable_static_website`
  (`405`) reports "does not offer static website hosting" instead of an internal error.

**Why**

- The Full tier had only been unit-tested. The plan sells Ceph RBD as attachable on any node, and PVE's reassign refuses
  two nodes even on shared storage, so the code refused it. The refusal was right for local disks only.
- The guard read a shared volume, which every node lists, as a leftover from a failover: no VM with a cloud-init disk
  could live-migrate on RBD or NFS.
- The website tab appeared for every RGW and failed with a bare 500 on a default gateway.

**Diagrams updated:** `c2-containers.md` (storage text).

## 2026-11-07: File share exports follow the project's addresses

**What changed**

- Every release of a public address now passes through one guard (`PublicIPRepo.release`), and network and subnet delete
  through the same one: the address leaves the project's exports first, under a per-project lock, and a NAS that refuses
  fails the release.
- The sync reconciles exports with the project's addresses. Project teardown deletes shares before the addresses go back.
- NFS exports squash root; a dataset is `777`. SMB account names are a hash, stamped on the dataset.

**Why**

- Exports were written only at create and on refresh, so a released address or CIDR reallocated to another tenant
  reached the first tenant's dataset as root. An address is only safe to reallocate once nothing lists it, and the row
  in `pvePublicIp` (or the SDN subnet) is what holds it, so that row goes last.
- The lock exists because a refresh during a release would write the address straight back. The sync reconcile covers
  exports that were already stale when this shipped, and anything edited on the NAS by hand.

**Diagrams updated**: `c3-components.md`.

## 2026-11-07: Protected servers and several API endpoints

**What changed**

- New `internal/cloud/pve/protect.go`: replication jobs, HA resources and node-affinity rules, gating, RPO state on the
  server row, `server_protection` billing, memory reservation in the scheduler, an operator migrate route.
- `config.apiUrls` and `config.caCert`: the PVE client fails over between endpoints and pins the cluster CA.

**Why**

- Local ZFS is pinned to one node; a site that needs a server to survive a node failure had no answer without Ceph.
- HA is added only after the first sync, since a failover before that has no replica to start from.
- Node-affinity rules with equal priority, not `/cluster/ha/groups` (gone in PVE 9): a recovered node must not pull the
  VM back on its own, a second interruption nobody asked for.
- A single `apiUrl` made the node hosting it a point of failure for the whole portal, exactly when HA is needed. Each
  node has its own certificate, so several endpoints need the cluster CA, not a fingerprint.

**Diagrams updated**: `c2-containers.md`, `c3-components.md`.

## 2026-11-07: P5 IaaS parity: server seeds, rebuild, snapshots, subnets, spread groups

**What changed**

- Server seeds (C3b): Planned -> Implemented. A server with user-data, vendor-data or instance metadata gets a
  platform NoCloud seed: a per-VM token URL on the API (`GET /api/v1/nocloud/{token}/{file}`) on a vnet with DHCP,
  a `cidata` CD written by the platform (`pve/seediso.go`) otherwise, or with `metadata.forceIso`. Any other
  server stays on PVE's own drive.
- New actions on a server: `SET_PASSWORD` (guest agent), `REBUILD` (boot-disk swap), `LIST_/CREATE_/ROLLBACK_/DELETE_SNAPSHOT`.
  New on a network: `ADD_SUBNET`, `REMOVE_SUBNET`, `SET_SNAT`. New on create: `spreadGroup`, `spreadStrict`, `metadata`,
  `networkInterfaces[0].subnet`.
- The client gets a public-IP card, a Snapshots tab, a subnets tab and the wizard inputs. The tab that created
  template images is now called Images, for what it does. All behind `/init` feature flags.
- `ProxCloudPlatform` adds `VM.GuestAgent.Unrestricted` and `Datastore.AllocateTemplate`.

**Why**

- A URL seed alone cannot work on EVPN or VLAN: cloud-init fetches it in the network stage, the local stage gives
  up on any CD once it sees a seed URL (lab-verified on cloud-init 25.1), and with no DHCP the guest then has no
  network to fetch with. A CD alone would put user-data on shared storage everywhere and need the upload privilege
  on sites that have DHCP. So the vnet decides.
- The ISO writer is ~150 lines of Go: `user-data` is not a legal ISO 9660 name, so the image needs Joliet, and the
  pure-Go options are whole disk-image libraries.
- Tenant data rides `vendor-data` and `meta`: on one key user-data wins, and a tenant metadata key cannot reach
  `dsmode` or `seedfrom`.
- Rebuild clones first and parks the old disk: a failed clone or move leaves the server as it was.
- A spread group is a tag and a scheduler preference because PVE 9's affinity rules are HA-only and strict.
- There is no router resource: the zone's VRF already routes all of a project's vnets and the isolation rules keep
  other projects out, so a router object would have nothing to decide.

**Diagrams updated**: `c2-containers.md` (Tenant VMs), `c3-components.md` (C3b).
## 2026-11-07: CI opens the built SPAs

Open item of the lab drill (DRILL-1). The same PR fixes console and quota bugs with no architecture
effect.

**What changed**

- New `spa-smoke` job in `test.yml`: builds each SPA, serves the production bundle and opens it in
  Chromium. A load error or a missing login page fails it.

- `ManagementCIDRs` leaves out a node that cannot answer and says so. `ReconcileIsolation` then keeps
  the DROPs in place and still sets the project's ACCEPTs.

**Why**

- tsc and vite build stay green on a bundle that renders a white page, which is how a react and
  react-dom split once reached a running console.
- One node down made every isolation reconcile fail with `595 No route to host`, seen live during a
  node outage. Network create and delete go through the same call, so they failed for every tenant.
  Dropping the failed node's networks instead would have opened a hole if only it knew one.

**Diagrams updated**: `c4-code.md` (C4.1 invariants).

## 2026-11-07: operator Create user makes a Keycloak login

Open item of the lab drill (DRILL-2).

**What changed**

- `POST /admin/user` creates the Keycloak account through `sso.KCAdmin`, keys the row by its id and
  returns a temporary password once. `DELETE /admin/user/{id}` removes the account too.
- Without the service account Create user answers 501 instead of writing a row.

**Why**

- The row had a random `sub` that no login could ever match, so the user could not log in and a later
  self-registration made a second row. Reusing the SSO service account adds no client and no secret:
  it already holds `manage-users` in the customer realm, on compose, the chart and the installer.

**Diagrams updated**: `c3-components.md` (note under C3a).
## 2026-11-07: API tokens get a scope and an expiry

**What changed**

- A personal access token has a scope, `full` or `read`, and an optional expiry. `pkg/auth.ClientKeyLookup`
  returns a `ClientKey`; a read token passes safe methods and the POST list route only.

**Why**

- P5-12 asked for platform API tokens; the tokens already existed. What was missing is limiting one: a token
  in a dashboard or a CI job should not be able to delete servers, or live forever. `/mcp` is refused for a read
  token because its tools can write.

**Diagrams updated**: none, `docs/auth.md` has the rules.

## 2026-11-07: volumes outlive their server (holder VM)

**What changed**

- New `internal/cloud/pve/holder.go`. A volume without a server sits on a per (project, node) holder VM; deleting a
  server moves its data volumes there by default, `?deleteVolumes=true` destroys them. Standalone create and delete.
- Holders are skipped by the SERVER sync and metering (no row, no bill, no quota) and by the scheduler; their disks
  stay VOLUME rows.

**Why**

- A Proxmox disk must belong to a VM, so "delete the server" used to delete data the tenant had detached on purpose.
  The UI warning that stood in for this is gone.
- Keeping volumes by default matches the safe reading of "delete a server": data loss needs an explicit tick.
- A holder per node because PVE reassigns a disk only within a node.

**Diagrams updated**: `c3-components.md` (PVE service).

## 2026-11-07: isolation rules get an owner, cover gateways, and reconcile in the sync job

Open items of the lab drill (DRILL-5, DRILL-6) and the coexistence note in the lab log.

**What changed**

- The sync job reconciles each project's isolation rules every cycle under the `sdn-apply` lock.
- A portal only rewrites DROPs with its own comment: bare `proxcloud:isolation` for the default
  pool prefix, `proxcloud:isolation/<poolPrefix>` otherwise. It only moves ACCEPTs inside its pool.
- `IN DROP` inside the pool, plus an `IN ACCEPT` per project next to its `FORWARD ACCEPT`.
- Rules are deleted by identity with the list's digest instead of by a remembered position.

**Why**

- Rules only reached a project at its next network change, so projects made before a rule change
  kept the old set indefinitely.
- A cluster normally has one portal, and that portal has to keep owning its rules outright so a
  changed pool or blocked list leaves nothing stale. The old code took that to mean every rule with
  the marker, so a second portal with another pool deleted the first one's DROPs at its next network
  change and left those tenants unisolated with no error. Scoping by owner keeps the one-portal
  behaviour and makes the second portal harmless. The default prefix keeps the old comment so no
  running cluster needs a migration.
- A gateway address is local to the node, so traffic to another tenant's gateway is input and no
  `FORWARD` rule sees it.
- PVE addresses rules by position, and a reconcile now runs without anyone asking for it, next to
  operators and possibly another portal editing the same list. A stale position would delete the
  wrong rule, possibly someone's DROP.

**Diagrams updated**: `c4-code.md` (C4.1), `c2-containers.md` (tables).
## 2026-11-07: TrueNAS client and file share product

**What changed**

- New `internal/cloud/truenas`: JSON-RPC 2.0 client over WebSocket and the share service. New provider kind `truenas`
  serving `SHARE` resources, with sync, teardown, a `share` billing resource and a "File shares" page.
- New dependency `github.com/coder/websocket` (ISC) for the client side of the socket.

**Why**

- TrueNAS 26 removes the REST API and revokes a key sent over HTTP, so a REST port would have had no future.
- Tenants on the Standard tier had no shared file product; the NAS is already there as the capacity tier.
- A share is one dataset per project, not the 1/N split across projects of the older design: per-project billing and
  quota come out exact, and no tenant ever shares a filesystem with another.
- Exports list tenant addresses because the NAS only knows a client by its source address. A private subnet behind
  SNAT arrives as a node address, which the NAS cannot tell apart per tenant, so it is left out of the promise.

**Diagrams updated**: `c1-context.md`, `c2-containers.md`, `c3-components.md`.

## 2026-11-07: RustFS tenant buckets behind objectBackend

**What changed**

- `internal/cloud/client`: `Client` now wraps an `objectBackend` with `Caps()`. `cephBackend` keeps RGW;
  the new `rustfsBackend` embeds its plain-S3 data plane. New provider kind `rustfs`
  (`ExternalService.ObjectClient` picks the backend); methods renamed to neutral names.
- RustFS ownership lives in the project's canned policy, the project quota in the API (sum of bucket quotas),
  and scanner usage keeps the last value when the scanner cannot answer.
- Extra S3 keys on RustFS are IAM users granted through bucket policies with a bare-name principal.
- Bucket billing: new attribute `quota_gb` next to `size_gb`; the priced attribute is the billing basis.
- The installer registers the RustFS it deployed as a `rustfs` provider at stage 60.

**Why**

- Standard-tier sites had a deployed RustFS but no tenant bucket product.
- RustFS has no bucket owner and no user quota, so isolation and quota have to live on our side.
- Lab check RUSTFS-POLICY-1 on 1.0.4 showed user principals do work in bucket policies, but only by bare
  name, so grants could keep RGW's model instead of moving to identity policies. The ARN form saves and
  silently matches nothing, which is why the principal form is per backend.
- A tenant able to delete a bucket directly would leave its ARN behind and reach the next owner of the
  name, hence the Deny on the project key and the clean-up of other policies at create.
- Scanner usage is sometimes unavailable; writing 0 would bill nothing for that interval.

**Diagrams updated**: `c1-context.md`, `c2-containers.md`, `c3-components.md` (C3 managed services).
## 2026-11-07: per-organization SSO (PR #45)

**What changed**

- New package `internal/platform/sso`: per-organization identity providers (OIDC and SAML), one
  Keycloak broker per org in the customer realm, created through the Admin API by the service
  account `proxcloud-idp-admin`. Token issuer, SPA and MCP stay as they were.
- Domains verified through DNS TXT, email-first discovery in the client console, JIT membership
  with group to role mapping, enforce-SSO with up to two break-glass owners, an operator list and
  emergency stop, org and operator console pages.
- `pkg/auth.Enforce` gets a guard hook. The SSO guard runs on every request and answers 403
  `sso_*`; on public paths a refused identity continues anonymous.
- `User.ssoAlias` binds a person to the IdP that provisioned them.
- Keycloak 26.8.2 in compose. `deploy/charts/proxcloud/files/keycloak-sso.json` is the realm
  fragment both compose and the chart apply with keycloak-config-cli. The installer turns SSO on
  and generates the service account secret.

**Why**

- Until now SSO meant one broker for every customer of the platform. One realm with a broker per
  org (plan option B) keeps a single issuer, so ADR 0003 holds and SAML comes for free.
- A tenant controls everything its IdP asserts, including the email claim on every login. That is
  why the rules sit in a per-request guard and not only in the JIT step: `users.Require` creates
  users on any route, and a rewritten claim must fail after the first login too.

**Deviations from the plan, found while attacking it**

- Domains: the unique index is on `verifiedDomain`, not `domain`. With a unique domain, anyone
  could squat a name they do not own by claiming it first.
- Account binding is new. Keycloak can end up with a foreign IdP linked to a victim's user (the
  victim follows an email link); the IdP then rewrites the email into its own domain and passes the
  domain gate on the victim's `sub`. The guard refuses an IdP other than the bound one, and for an
  unbound account checks the address ProxCloud already had. Binding state is read fresh: an early
  cached version let a brand-new account through.
- The guard has no exemptions for `/user` and `/account`. One rule is simpler, and the console shows
  the refusal from the 403.
- Enforcement also covers members of the org, not only addresses in its domains. A member could
  otherwise change their email to leave the rule. Enforcing needs a break-glass owner.
- `proxcloud-sso` is a marker scope: while any org has SSO configured, a token without it is refused.
  Without it a self-registered MCP client could drop the mapper and make a brokered session look
  like a local one, skipping the domain gate.
- `SweepForeignUsers` removes Keycloak accounts created by an IdP asserting a foreign address, which
  otherwise block the real owner at "account already exists". This adds `manage-users` to the
  service account. No `manage-realm`.
- Metadata is fetched by the API behind an SSRF guard and handed to Keycloak as a file, so Keycloak
  never dereferences a tenant URL at configuration time.
- No custom first-broker-login flow: Keycloak's stock flow has no automatic link, and the IdP pins it
  by alias. No `verifyEmail` in the chart realm: an install without SMTP could not register anyone,
  and `email_verified` already fails closed.
- Keycloak 26.8 needs the `kc-admin-api` scope on Admin API tokens. keycloak-config-cli has no 26.8
  image; `6.5.1-26.5.5` was verified against 26.8.2.

**Known ceilings**

- A foreign-domain Keycloak account can exist for up to 5 minutes until the sweep.
- Keycloak calls the token and JWKS URLs at login; they are checked when configured, not on each call.
- A domain stays verified if the TXT record is later removed.
- With operators in the customer realm (compose default), brokered sessions are refused on operator
  clients, but that layout is for development only and the API logs a warning.

**Diagrams updated:** c1-context.md, c2-containers.md, c3-components.md (C3a), c4-code.md (sequence d).

## 2026-11-07: payments port (Airwallex, gateway factory, bank-transfer submit, invoices, record payment)

**What changed**

- `payment` gets an Airwallex gateway next to Stripe, selected per payment integration by a
  gateway factory (`payment.NewGateway`). The `Gateway` interface gains refund polling,
  releasing the 1.00 card-verification hold and a credentials ping (the admin health check).
- Card registration is now a small authorization hold that is released once the card is saved.
  Collect creates and confirms the charge in two steps with an idempotency key.
- A deposit confirm claims the PENDING transaction atomically (PENDING to PROCESSING), so
  repeated or concurrent callbacks and the scanner credit once; a settle error hands the claim back.
- Bank transfer, customer side: submit (transfer date, bank reference, note, proof of at most
  2 MiB), cancel, and proof download; finance is mailed on submit. The admin list never carries
  the proof bytes; the proof streams from its own route.
- `billing` gets invoice numbers (`INV-<year>-<seq>`, stamped once on leaving OPEN), invoice and
  credit-note PDFs with the operator as issuer, billing contacts, and a PREPAID or POSTPAID
  payment mode (POSTPAID charges the saved card when a bill is issued).
- Operators record an offline payment on a SENT bill: `POST /admin/bill/{id}/record-payment`
  and the MCP tool `record_bill_payment`.
- Mail carries attachments (the invoice PDF); the `pgdoc` store gains an atomic counter and
  nested transactions join the outer one; four mail templates are added.
- Admin: Airwallex integration form, bank-transfer proof download, record-payment dialog,
  invoice numbers. Client: Airwallex Elements for deposits and cards, bank-transfer panel,
  payment mode, invoice recipients.

**Why**

- A second card gateway removes the dependency on one provider and covers customers Stripe
  does not serve; the factory keeps the services unaware of which provider an integration is.
- Callbacks are unauthenticated redirects. Reading the outcome from the gateway and claiming the
  transaction before crediting is what stops a replayed or raced callback from minting a second
  credit. There is no webhook endpoint, so there is no signature to verify; the gateway is the
  only source of truth.
- Wire transfers are common for business customers, and the operator needs the customer's
  reference and proof to reconcile one; recording a payment closes the loop for payments that
  never touch a gateway.
- Tax invoices need a gapless number and an issuer block; credit notes and recipients are
  required to refund and to reach accounts payable.

**Diagrams updated**: C1 (Airwallex now implemented), C3c (payment, gateway factory, billing,
invoice and credit note rows and nodes).

## 2026-11-07: P7 managed Kubernetes, DBaaS and split mode (branch feat/p7-k8s)

**What changed**

- Managed K8s create on Proxmox (C3e): Planned -> Implemented. New chart `proxmox-kamaji-cluster`; the create path
  resolves flavor, network, addresses and credentials, with one MachineDeployment per PVE node.
- DBaaS create on Proxmox (C3e): Planned -> Implemented. The ten missing actions and create-with-restore are ported;
  endpoints come from a MetalLB pool, replicas spread hard across zones, backups go to any S3 endpoint.
- Services cluster, Cluster API + CAPMOX, MetalLB (C2): Planned -> Implemented. Installer stage 50, `mode: split`.
- K8s node template pipeline (C2): Planned -> Implemented, with image-builder.
- proxmox-csi disks (`-pvc-` volumes) no longer sync as the project's volumes.
- Applications are listed per provider label, since one cluster can host both a kamaji and a dbaas provider.
- Databases moved to `pc-db-<projectId>` namespaces: their default-deny NetworkPolicy cut tenant control planes in
  `pc-<projectId>` off from their workers when both shared a cluster.
- Removed from the add-on menu until they are wired: node problem detector, monitoring, NVIDIA GPU operator, reloader.
- Node group autoscaling is refused, and GPU flavors for node groups.

**Why**

- Pinned pools rather than a cloud controller manager: PVE clones to local storage only on the template's node, so
  workers are pinned to a node anyway, and the pin gives the zone label without another token in the tenant cluster.
- The worker's route to the PVE API goes through a Service on the services subnet, since tenant vnets are blocked from
  the management network, and its CSI token is scoped per cluster because a tenant can read it.
- The manager-level CAPMOX credential stays empty because it silently overrides `credentialsRef`: that is what
  upstream issue #513's error turned out to be here. The cloud-init check is off because on PVE 9 it needs
  `VM.GuestAgent.Unrestricted`, which is root in every guest.

**Diagrams:** C2 (containers, deployment), C3e.

## 2026-11-07: P4 metering foundations (branch feat/p4-metering)

**What changed**

- Proxmox state sampler (C3c): Planned -> Implemented. `pveStateSync`, every minute: one
  `/cluster/resources` page per provider reconciles SERVER, IMAGE and FLOATING_IP rows of every
  project, carrying agent IPs and the GPU count from the cached row.
- Proxmox task poller (C3c): Planned -> Implemented. `pveTaskPoll`, every 20 seconds, per-node
  cursor, UPID dedupe; re-syncs the project, audits other users' tasks, and backs `LIST_EVENTS`
  (was an empty stub).
- VM identity: portal-created VMs carry a `pc-c-<unix>` tag. A row whose identity changed is
  archived and a new one inserted in the same pass, disks included, so a reused vmid gets a new
  row and bill item. The portal also archives a row older than its own create.
- Traffic (C3c): Planned -> Implemented. `metrics.PVEFetcher` reads public-NIC counters from
  `status/current` every minute into `nicCounter` with reset-aware deltas. `pve` is the new default
  source of a Proxmox provider.
- Public IP and image billing: Planned -> Implemented. FLOATING_IP rows derive from the allocations
  (one per allocation, deletable, which detaches the NIC); new `image` resource type on `size_gb`.
- GPU count comes from `hostpciN mapping=` on the full sync, tags being only the fallback.
- Rating engine: a started unit is a billed unit, `getTimeUnitsDiff` floors at 0, rows archived this
  cycle are fed back with `DeletedAt`, `OVERWRITE_TOTAL` is stored bare on the first charge too.
- Staleness policy (C3c): new. Last-known state for 30 minutes, then the provider's resources stop
  billing, the gap is written off (`SkipInterval`, new on the `billingapi` wire contract), and an
  `ERROR` log line and a `METERING_STALE` audit event fire once.
- Admin API refuses a rule pricing a usage attribute unless it is `OVERWRITE_TOTAL` on an hour or
  minute cadence (an unnamed apply method defaults to overwrite).
- Removed: the inert `load_balancer` price type (provider, catalog entry, seed rule).

**Why**

The cache was refreshed every 15 minutes and keyed on the vmid alone, so state changes outside
the portal lagged charges, and PVE's reuse of the lowest free vmid let a new VM inherit the old VM's
row and bill item. Hour rules lost the first partial hour and the last interval of every
resource. One page per provider instead of 3N calls makes a 60-second cadence affordable, and
the 2-minute grace exists because pmxcfs lags: without it a just-created VM would be archived and a
just-deleted one resurrected. The stamp replaced `meta: ctime` as the identity because a clone keeps
its template's ctime (verified on PVE 9.2), so ctime only separates VMs created from scratch. A
started hour bills in full so that a resource's bill is a simple count of clock hours; truncating
would make any VM younger than an hour free. The write-off exists because `NotEligibleForBilling`
alone only delays a charge: the watermark would stay and recovery would back-bill the whole outage.
Status/current was picked over a metric-server push because it needs nothing installed on the
nodes; its ceiling is the traffic between the last sample and a counter reset.

An external billing service must mirror the rating changes (`getTimeUnitsDiff`, the first
`OVERWRITE_TOTAL` charge, `SkipInterval`).

**Diagrams updated:** C3c, C3b table.

## 2026-11-07: tenant isolation moves to cluster firewall rules, EVPN gets platform IPAM

Found by the end-to-end lab drill on PVE 9.2.

**What changed**

- Tenant isolation is now a managed rule set in the cluster firewall (`proxcloud:isolation`
  rules, one ACCEPT per project) instead of per-vnet firewall rules. It also drops traffic
  from the pool to the nodes' management networks and a new `network.blockedCidrs`.
- On a zone without DHCP (EVPN, VLAN) the platform allocates each server's `net0` address,
  sets it through cloud-init and pins `ipfilter-net0` to the `/32`. The allocation rows live
  in `pvePublicIp` on NIC `net0`; only `net1` rows count against the `floatingIps` quota.
- A public NIC takes the default route; attach and detach answer `rebootRequired`.
- `ResolveVM` reads power state and config from the node, not from `cluster/resources`.
- A failed project deletion stays `DELETE_IN_PROGRESS` and is retried, and `DELETE
  /project/{id}/now` now actually deletes.

**Why**

- Vnet `FORWARD` rules only see frames switched inside one vnet bridge. Traffic between
  subnets is routed by the node, so with the old rules one tenant reached another, and
  through an exit node's leaked VRF route also the node management network and storage.
- PVE refuses `dhcp` on an EVPN zone: network create failed outright, and DHCP is simple-zone
  only. A static address also lets ipfilter pin the exact address, which closes the
  spoof-a-sibling ceiling.
- With a default route on both NICs, replies from a public address left through the overlay.
- `cluster/resources` lags a finished task by seconds, so a resize right after a stop
  restarted the VM.
- A rollback to `ENABLED` after a half-done teardown showed a broken project as healthy and
  was never retried.

**Diagrams updated**: `c4-code.md` (C4.1, C4.2, sequences).

## 2026-11-07: P6 installer and image pipelines

**What changed**

- Installer (C2c): Planned -> Implemented. `installer/` is one Ansible entrypoint,
  `make install INVENTORY=...`, in `allinone` mode: preflight, Proxmox identity, NAS stores,
  OS templates, k3s (`mgmt.placement: ssh | pve-vm`, always `--cluster-init`), the platform
  through ArgoCD Applications with inline values, the object store, and registration through
  the admin API. Day-2: `upgrade`, `templates`, `storage-rebench`, `add-node`, `remove-node`,
  `mgmt-scale`, `rustfs-upgrade`, `rustfs-rollback`. `split` mode stays Planned with P7.
- VM template pipeline (C2c): Planned -> Implemented. `images/build.py` (vendor image, Packer,
  smoke test, publish by tag, prune) runs from the installer and from
  `.github/workflows/vm-templates.yml`, which has no PR or fork trigger.
- Template discovery (C3b): new. The catalog comes from cluster tags (`pc-public`,
  `pc-img-*`, `pc-v-*`) in pool `pc-templates`; `config.templates` is now an optional pin or
  overlay. Server create clones the target node's own copy, so a local-disk site is no longer
  pinned to one node.
- `proxcloud-api admin-key create`: new. A non-interactive Admin-API key, minted through the
  database; the one writer path (`admin.NewAdminAPIKey`) is shared with the endpoint and the
  debug trigger.
- Chart: CloudNativePG and a new `RabbitmqCluster` are the defaults, the bitnami subcharts
  are opt-in (`values-dev.yaml`). `cnpg.keycloak` and `auth.*.discoveryUri` added.
- RustFS (C2): Planned -> Implemented as the internal object store; tenant buckets stay
  Planned. Platform-owned VMs (C2b): Planned -> Implemented, except the services cluster.
- New `ProxCloudImages` role and `images@pve!packer` token.

**Why**

- A first install took hand-run `pveum`, hand-made templates and psql seeds. The plan's
  v3.1 decision is one command with the easiest default for every choice, each overridable.
- Tags, not config, because a weekly rebuild changes template ids: a catalog in config goes
  stale on every run. The pool is the ownership proof, a tag alone is not.
- Per-node copies, because PVE clones across nodes only from shared to shared storage (the
  P3 lesson): with local VM disks, one template meant every VM on one node.
- `ProxCloudImages` uses `Sys.AccessNetwork` instead of `Sys.Modify` on `/`, and has no
  ACL on `/vms`, so the pipeline token cannot touch a tenant VM.
- k3s's bundled Traefik and ServiceLB replace MetalLB and nginx-gateway-fabric in `allinone`:
  one host needs no VIP pool, and every extra component is one more thing to pin and upgrade.
  They return with the services cluster.
- cert-manager is always deployed, not only for ACME, because the RabbitMQ operator's webhook
  needs it (operator v2.23).
- The operator's own Secret carries the RabbitMQ credentials, so there is one less secret
  to generate and rotate. The API reads it directly.
- The admin realm is separate from the customer realm: any login in the admin realm is an
  administrator, and the customer realm allows self-registration.

**Diagrams updated:** c1-context.md, c2-containers.md (C2b, C2c, tables), c3-components.md (C3b)

## 2026-11-07: console and server detail match what Proxmox serves

No component changed. The wizard honors the boot volume type, offers the project's own
images and sends one network; the serial console speaks the `termproxy` framing; PVE write
calls run on a context detached from the client connection, because a browser going away
mid-clone left a half-built VM. Fields the backend ignored were removed rather than kept
(fixed IP, DNS and gateway on networks, volume name, security group description, ether type).

## 2026-10-28: P3 storage foundation and honest UI (branch feat/p3-storage, PR TBD)

Summary of the P3 slices below (P3-1 to P3-10); the per-slice entries carry the detail.

**What changed**

- Capability detection (C3b): Planned -> Implemented. `pve/capability.go` derives each
  storage's type, sharing, content, snapshot/thin/live-migrate/replication support, tier,
  default class and per-node free space from the cluster; it runs every sync cycle, on admin
  Re-detect and on every profile save. Admin class override per storage; the installer's
  fio result is a suggestion only.
- Storage profiles are validated against detection (flags may only downgrade; parsed flags
  are also clamped to the detected capabilities on every read, so a profile written on
  provider create cannot claim more), gain a
  derived tier and class, a `label`, and `bootDisk` / `dbaas` caps. A capacity-class
  profile never takes boot disks, databases or snapshots.
- Server create: placement restricted to nodes where the profile's storage is active and
  keeps `storageHeadroomPct` (default 10 %) free; a template on shared storage clones to a
  picked node whose profile storage is shared too (PVE clones cross-node only shared to
  shared), a local template or a local profile pins to the template's node; refusals are
  409 with the reason.
- Volumes: add-volume free-space check, same-node attach gating (PVE's disk reassign needs
  both VMs on one node), `LIST_ATTACH_TARGETS`,
  `RETYPE` via `move_disk`, delete of detached disks; per-disk `profile` and
  `storage_class` reach billing.
- Client: `/init` `features` per provider and `platformConfiguration.hiddenServices`; the
  client hides actions the backend would reject and warns on capacity types and on server
  delete.
- Docs: `cloud-integration.md` (new *Storage capabilities and placement* section, provider
  document, accessors, sync job, create sequence), `configuration.md` (provider storage
  keys), `data-model.md`, `glossary.md`, `architecture.md`, the admin guide
  *Connecting a Proxmox VE Cluster* (new *Storage* section) and the client guides
  *Block Volumes* and *Working with Servers*.

**Why**

- Cross-node clones from a template on local storage, and cross-node attaches of local
  disks, failed inside Proxmox with raw 502s after the platform had already committed to a
  node.
- The scheduler ignored free space, so a nearly full pool was picked and the clone failed
  late (or filled the pool).
- The client offered actions every Proxmox request rejected or silently ignored (rebuild,
  rescue, set password, user-data, boot-time data volumes, ports, subnets, volume
  snapshots, attach to any server).
- Nothing stopped tenants from putting boot disks, databases or snapshots on the HDD NAS,
  whose RAIDZ HDD plus sync NFS gives single-disk IOPS, and operators could not price it
  apart.

**Diagrams updated:** c2-containers.md (storage tiers table and text), c3-components.md
(C3b capability detection, Scheduler, PVE service, Sync job, Provider config, Project
cloud handlers, Platform config, Billing resources, DBaaS rows), c4-code.md (sequence a:
create server)

## 2026-10-28: Capacity HDD (NFS) profile and capability gating (P3-9, S18)

**What changed**

- Storage profiles gain a derived `tier` (full only when every storage is Ceph) and
  `class` (the lowest effective class of their storages), an optional `label`, and the
  `bootDisk` / `dbaas` caps (`false` downgrades). A capacity-class profile never takes
  boot disks, databases or snapshots; a profile save claiming them is refused (400).
- API gates: server create on a profile without boot disks is 409; `RETYPE` of a boot
  disk onto one is 409; an image (server snapshot) of a server with an attached disk on
  capacity storage is 409; a database create whose storage class is named after a
  profile closed to databases is 409.
- The volume sync stamps each disk's own profile and storage class (`volume_type` now
  follows the disk's profile, not the VM's). The volume billing resource exposes
  `profile` and `storage_class`, so price rules can price "capacity" separately.
- `LIST_VOLUME_TYPES` returns `displayName`, `tier`, `class`, `bootDisk` and `dbaas`.
  Client volume create and retype label capacity types "HDD, not for databases" and
  warn; the admin profile editor flags capacity profiles.

**Why**

- The HDD NAS is the Standard tier's capacity store, never the hot VM-disk tier: RAIDZ
  HDD with sync NFS gives single-disk IOPS. Tenants must not land boot disks, databases
  or snapshots there, and operators need to price it apart.

**Diagrams updated:** c2-containers.md (storage tiers table and text), c3-components.md
(Provider config, Billing resources and DBaaS rows)

## 2026-10-28: Honest client UI and managed-service switch (P3-6, P3-7, P3-8)

**What changed**

- `GET /init/{projectId}` gains `features`: per attached provider id, the optional actions
  its backend serves (`cloudFeatures`). Proxmox serves `serverSnapshots` (image from a
  server) and `volumeRetype` (only with two or more storage profiles). No backend serves
  rebuild, rescue, set password, user-data, boot-time data volumes, ports, subnets or
  volume snapshots yet, so the client hides them.
- `platformConfiguration.hiddenServices` (service slugs) is dropped from the `/init` menu,
  so the client hides Kubernetes, Databases or Object storage entirely. The admin
  System > Platform page has the toggles; providers keep syncing.
- Client: server delete dialogs warn that every volume of the server is deleted, detached
  ones included; Create volume picks the server; Attach lists `LIST_ATTACH_TARGETS`;
  Delete shows only for detached volumes; the server Network tab shows the guest-reported
  addresses when the provider has no ports.

**Why**

- The client offered actions every Proxmox request rejected (or silently ignored, such as
  user-data and boot-time data volumes), and operators had no way to hide a managed service
  that is not ready to sell.

**Diagrams updated:** c3-components.md (Platform config and Project cloud handlers rows)

## 2026-10-28: Volume attach gating, retype and delete (P3-4, P3-5)

**What changed**

- Attach to a server on another node is refused with 409: qemu-server's disk reassign
  (`move_disk target-vmid=`) dies with "Both VMs need to be on the same node" even on shared
  storage. A target with no free disk slot is 409 too. New volume action
  `LIST_ATTACH_TARGETS` returns the servers on the volume's node (none while it is
  attached).
- `RETYPE` (`newType` = profile slug) moves the disk with `move_disk storage=<profile
  storage on the VM's node> delete=1`. The target must hold VM disks, be active on that
  node and keep the headroom free; otherwise 409. The old cache row is archived, the sync
  adds the new volid.
- `DELETE` of a volume destroys a detached disk (drops its `unusedN` entry); an attached
  one answers 409 "Detach the volume before deleting it". Volume create still needs
  `serverId` (400).
- New `pve.ConflictError`, `Service.AttachTargets`, `Service.RetypeVolume`,
  `Service.DeleteVolume`; handlers map `ConflictError` to 409 (`pveVolumeErr`).

**Why**

- Cross-node attach of a local disk failed inside PVE with a raw 502, there was no way to
  learn which servers were eligible, and detached disks could neither be deleted nor moved
  to another volume type.

**Diagrams updated:** c2-containers.md (storage tiers text), c3-components.md (PVE service
row)

## 2026-10-28: Template placement and capacity-aware scheduling (P3-1, P3-2)

**What changed**

- Server create reads live storage capabilities and the template's config. A template whose
  volumes (disks, EFI/TPM state, cloud-init and ISO drives) all sit on shared storage is
  full-cloned with `target=<picked node>` and `storage=<profile storage on that node>`
  only when that profile storage is shared as well: qemu-server's clone dies with "can't
  clone to non-shared storage" for a cross-node clone onto local storage. A template with
  any volume on local storage, or a local profile, is pinned to the template's node; when
  the storage profile is not active there the create answers 409 with the reason instead
  of a 502 at clone time.
- Scheduler (`PickNode`) skips a node whose profile storage is inactive or would keep less
  than `config.storageHeadroomPct` (default 10 % of its capacity) free after the root disk.
  Data-volume create (`AddVolume`) runs the same check on the server's node and answers 409.
- `PVEStorageProfile.Nodes` + `pve.ActiveStorageNodes` replaced by
  `PVEStorageProfile.Placement(caps)` (node -> storage state); new `pve.StorageHasRoom`,
  `pve.TemplateShared`, `pve.ErrStorageFull`; `AddVolume` takes the headroom.

**Why**

- Cross-node creates from a local template failed inside PVE with a raw 502, and the
  scheduler ignored free space, so a full pool was picked and the clone failed late.

**Diagrams updated:** c2-containers.md (storage tiers text), c3-components.md (Scheduler
row), c4-code.md (server create sequence)

## 2026-10-28: Storage capability detection (P3-3, P3-10 API part)

**What changed**

- Capability detection (C3b): Planned -> Implemented. New `internal/cloud/pve/capability.go`
  derives per storage, from `GET /storage` and `GET /cluster/resources?type=storage`: type,
  shared, content, snapshots, thin, live migrate, replication (`zfspool` only), tier
  (`full` for rbd/cephfs, else `standard`), a default class from a static type table, and
  per-node active/total/avail.
- Provider config gains `config.capabilities` (written by detection: every services-sync
  cycle, the new admin `POST /admin/service/{id}/storage/detect`, and every storage-profile
  save) and `config.storageClasses.<id>` (`class` = admin override, set through the new
  `PUT /admin/service/{id}/storage-classes`; `suggestedClass` = installer fio result, shown
  only).
- Behaviour change: a `storageProfiles` save on a Proxmox provider is validated against a
  live detection (storage exists, active on its node(s), has `images` content, flags only
  downgraded). A cluster that cannot be reached rejects the save.
- Behaviour change: `PVEStorageProfile.Nodes` takes the active storage map; `*` now means
  "nodes where the storage is active" instead of "all nodes", and explicit node entries are
  dropped when their storage is inactive there. A server create on a profile with no active
  storage answers 409 instead of trying a node that cannot hold the disk.
- Admin UI: provider Storage tab (capabilities, active nodes, detected/suggested class,
  override select, Re-detect button).

**Why**

- Profile flags were admin-declared and unchecked, so a profile could claim shared or
  replication on local storage, or map a storage that is disabled on a node, and placement
  failed late at clone time. Detection gives the honest baseline the P3-4 attach gating and
  P3-9 caps enforcement build on.

**Diagrams updated:** c2-containers.md (storage tiers), c3-components.md (C3b diagram and
table), c4-code.md (server create sequence)

## 2026-10-28: Remove OpenStack remnants

**What changed**

- Dead OpenStack code paths are deleted: the gophercloud dependency, the Swift half
  of the object-store client, the `OS_*` / `openstack.*` config keys (the default
  region is now `PROXCLOUD_DEFAULT_REGION` / `proxcloud.default-region`, default
  `default`), the stale `/api/v1/notifications/` public-path entry, and the
  OpenStack-only client, admin and mgmt routes (`/debug/cloud`, metadata, service
  auth and details, discovery, project imports, unassociated projects, placement,
  reseller, availability zones, share protocols, VHI-ostor, Gnocchi granularity,
  volume-type writes) with their MCP tools and admin UI tabs.
- Persisted names now match the backend: table `gnocchiMetrics` is `usageMetrics`,
  job `gnocchiMetricsFetch` is `usageMetricsFetch`, download types
  `OPENSTACK_SWIFT_BUCKET` / `OPENSTACK_CONSOLE` are `OBJECT` / `CONSOLE`
  (`OPENSTACK_S3_OBJECT` is gone), the Gnocchi metrics source and the two Ceilometer
  Prometheus schemas are removed (only `libvirt-exporter` remains, pending a Proxmox
  schema).
- Public Admin API: `configuration.cloud.provider` reports the real provider kind
  (`PROXMOX`, `CEPH_S3`, `KAMAJI`, `DBAAS`) with a `proxmox.pool_prefix` block;
  `provisioned_services[]` carries `provider`, `region` and `pool` instead of the
  `openstack` block, and the `openstack_project_id` filter is gone.
- Managed K8s and DBaaS (C3e): the create-path stubs are renamed
  `cloud_kamaji_create.go` / `cloud_dbaas_create.go`; Cinder CSI, Octavia
  annotations, keystone application credentials, Glance image ids and neutron RBAC
  plumbing are removed, with one `TODO(P7)` at each seam naming the Proxmox piece
  (CAPMOX, proxmox-csi, MetalLB). Read, sync and delete are unchanged.
- CI: the rebrand gate also fails on OpenStack-era terms (this file and
  `countries.json` excluded).

**Why**

- **Misleading operators and API clients.** Dead paths and OpenStack wire fields
  (a fixed `OPENSTACK` provider value, empty `openstack` blocks, admin tabs and MCP
  tools that changed nothing on Proxmox) suggested features that do not exist and
  hid the real provider, pool and region. Names now match the Proxmox backend.
- **No installed base.** There are no deployed installs, so tables, jobs and enum
  values are renamed outright, with no compatibility shims.

**Diagrams updated:** c3-components.md (C3e stub file names). No diagram shape
changed.

## 2026-10-28: PR #16 tenant isolation, VM firewall, quota hardening

**What changed**

- Tenant networks (C2b, C3b, C4.1): every vnet now carries managed forward rules
  that accept the project's own subnets and drop anything else headed into the
  provider's `cidrPool`. New isolation mode `evpn-per-project` gives each project
  its own EVPN zone (id `ZoneIDFor(projectId)`); `shared` stays the default.
- Network create (C4 sequence b): the CIDR is picked under the platform `sdn-apply`
  lock, must sit inside `cidrPool` and must not overlap any subnet on the cluster.
  Isolation rules are written before the SDN apply. `cidrPool` is now required on
  Proxmox providers (breaking).
- VM firewall (C4.2, sequence a): `firewall=1` on every NIC, ipfilter and macfilter
  anti-spoof, inbound default DROP, a per-project `default` security group created at
  bootstrap. Cloned NICs beyond `net0` are removed. The firewall is set before the
  first boot; a failure destroys the VM. Server create now requires one of the
  project's networks (breaking).
- Public IPs (C2b, C3b, C4.2): new public IP pool per public network (`pvePublicIp`
  table) with a `floatingIps` quota; the address is pinned by ipfilter; the
  management bridge is refused.
- Test connection (C2 trust boundaries): refuses a cluster with the datacenter
  firewall off or a node on the legacy iptables firewall; warns on missing token
  privileges and on `root@pam` tokens. Least-privilege roles documented in
  `docs/proxmox-permissions.md`.
- Quota (C3b, C4.3): the provider default quota is seeded onto new projects; the
  gate fails closed (503) when usage cannot be read; resize, volume create and
  extend, and the boot disk are counted.
- Teardown (C4 sequence c): project teardown also removes the project's vnets,
  isolation rules, EVPN zone and security groups, and releases its public IPs. The
  scheduled deletion job now runs the same teardown (it used the old cloud write
  path, which never reached Proxmox resources).
- Identity (C3a, C2 trust boundaries): `email_verified` is read from the token
  and mirrored to `emailConfirmedAt`; org add-member and project invites match
  IdP-verified emails only.

**Why**

- **Cross-tenant reachability.** All tenant vnets shared one SDN zone with no rules
  between them, so a tenant VM could reach another tenant's VMs. The zone routes
  between its vnets; only firewall rules (or a separate VRF plus rules) stop it.
- **Spoofing.** Without `firewall=1`, ipfilter and macfilter, a VM could send with
  any source address, including another tenant's or a public address it did not
  hold. A template made from a VM with a public NIC would also have handed that NIC
  and its address filter to every clone.
- **Unbounded and untracked resources.** Public addresses had no pool and no record
  of who held them, and a failed usage read let a create through. Without a default
  quota a new project could consume the whole cluster. Quota now bounds what is not
  yet billed (public IPs, templates) and fails closed.
- **Account takeover through unverified email.** Anyone can register an account with
  an email address they do not own. Matching people by unverified email let such an
  account be added to an organization or claim a project invite meant for the real
  owner.
- **Silent misconfiguration.** With the datacenter firewall off, or a node on the
  iptables firewall, every rule above is silently unenforced; the preflight turns
  that into an error.

**Diagrams updated:** c1-context.md, c2-containers.md (C2b, trust boundaries),
c3-components.md (C3a, C3b), c4-code.md (C4.1 to C4.3, sequences a, b, c).

## 2026-10-28: Initial C4 model (baseline: initial ProxCloud release)

**What changed**

- Baseline of the model as of the initial ProxCloud release: a multi-tenant
  private-cloud portal and billing system for Proxmox VE. One Go API
  (`/api/v1`, SigV4 `/admin-api/v1`, `/mcp`, SSE, management port), customer and
  operator React consoles, PostgreSQL (JSONB document store), RabbitMQ, Keycloak,
  Helm charts and GitHub Actions CI publishing to ghcr.io.
- The IaaS backend is Proxmox VE (`internal/cloud/pve`): pools per project, full
  clones, SDN networks, cluster-firewall security groups, storage profiles, GPU PCI
  mappings. Tenant buckets run on Ceph RGW.
- Code base rebranded to ProxCloud (module, `PROXCLOUD_*` config, image names), with a
  CI gate that rejects old brand strings.
- Planned elements drawn from the roadmap: installer, Proxmox native metering
  samplers, HA and replication, TrueNAS and RustFS for the Standard storage tier,
  Proxmox Backup Server, per-org SSO, managed Kubernetes and DBaaS create on Proxmox,
  VM and node template pipelines, Airwallex.

**Removed (not drawn)**

- The OpenStack compute, network and identity backend; only the Ceph RGW bucket
  client survives in `internal/cloud/client`.
- The OpenStack notification relay (notifier); resource state now comes from the
  15-minute Proxmox sync.
- OpenStack-only managed-service legs: managed Kubernetes and DBaaS create on
  OpenStack are stubs that fail with an explicit error until the Proxmox versions land.
- Gnocchi as a metrics source; traffic metering uses an optional
  Prometheus-compatible source, off by default for Proxmox providers.

**Why**

- ProxCloud targets Proxmox VE private clouds. Keeping the OpenStack paths would
  have meant shipping code with no backend to run against; the bucket surface was
  backend-agnostic and stayed.

**Diagrams updated:** all four files created.
