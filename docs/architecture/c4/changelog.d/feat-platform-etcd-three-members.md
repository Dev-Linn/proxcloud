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
