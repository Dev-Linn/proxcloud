### Fixed

- **The first Service of type LoadBalancer of a Kubernetes cluster gets its load balancer again** (#1195). On a
  provider with `config.cluster.loadBalancer`, building the cluster's two appliances ended the API process, which
  started again and tried again, since v0.16.0. No user is behind that build, and it read one's name. A balancer that
  was left in `BUILD` by it is built after the upgrade, with nothing to do. If the attempts of before the upgrade
  filled the project's quota, that can take up to half an hour, until their holds run out
  (`internal/platform/project/cloud_writes_pve.go`).
- **A fault in the background work of a load balancer no longer ends the API** (#1195). A panic is one error line in
  the log (`load balancer: panic`), and the work is tried again (`internal/platform/project/cloud_lb_pve.go`).
- **Repeated builds of a load balancer's appliance hold one server of the project's quota, not one each** (#1195). A
  build that fails gives its hold back at once. An attempt takes over the hold of one whose process ended
  (`internal/platform/project/cloud_quota_reserve_pve.go`). One build runs at a time per balancer: a replace of the
  appliances answers 409 while one is being built, and a balancer is deleted, by hand or with its cluster, only after
  the build or the replace has ended.
- **An API that stops while it builds a cluster's load balancer leaves no appliance and no address behind** (#1195).
  A finished appliance the balancer did not name yet took a server of the quota and was billed; it is removed before
  the next build, also when that build finds no host, or by the next look at the balancer once its host is back. An
  address no Service had yet was billed next to the one the Service got; the Service gets it now
  (`internal/platform/project/cloud_lb_pair_pve.go`, `cloud_lb_cluster_pve.go`).
- **The disk of a new server counts in the `diskGb` quota at once** (#1195). It counted only once Proxmox listed the
  disk, up to a sync later, so the next create could pass the limit. A server from an image larger than its flavor's
  disk counts as large as the image
  (`internal/platform/project/cloud_quota_pve.go`).
- **A cluster's load balancer reaches the workers on a network in a `simple` zone** (#1195). The traffic of such a zone
  stays on its host, and the appliances could be built on another one. The first one goes to the host with most of the
  cluster's running workers now, and is not built while no worker runs; the second one goes to the first one's host. A pair
  that an earlier release built on the wrong host stays there (`internal/platform/project/cloud_lb_pair_pve.go`).
- **Two public addresses asked for at the same moment no longer pass the `floatingIps` quota** (#1195). The check and
  the allocation are one step per project, for a cluster's Services, a server's public network and a load balancer
  (`internal/platform/project/cloud_quota_reserve_pve.go`).
- **A Service says why its load balancer is not there** (#1195). While the cluster's balancer reads `ERROR`, the
  Service gets the Warning Event `LoadBalancerNotReady` with the reason, for example a full quota, and what happens
  next. The API log has the cause of a build that failed (`docs/managed-k8s.md`).
- **A load balancer whose first builds failed no longer reads `ERROR` while its new appliances start** (#1195). The
  20 minutes an appliance has to become ready count from its build, not from the balancer's row
  (`internal/platform/project/cloud_lb_pair_pve.go`).
