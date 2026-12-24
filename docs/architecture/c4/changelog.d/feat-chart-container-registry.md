## 2026-12-25: a chart for the platform's container registry

**What changed**
- New chart `deploy/charts/proxcloud-registry`: one pod with Zot and ProxCloud's front in the namespace `registry`, a load
  balancer address of its own, the storage class `std-registry` with a speed limit, a volume that no sync deletes, and a
  network policy. It is off by default, published by the tag `proxcloud-registry-v*`, in no BOM, and no run installs it.
- New trust boundary inside the pod: Zot takes nothing but passes signed by the portal's key for this host, and listens on
  127.0.0.1 only.

**Why**
- The images are on a volume of their own and not on the internal object storage, because that holds the backups and the
  write-ahead log of the databases: customers who fill it would stop them.
- Only a publicly trusted certificate is offered. Laptops, CI machines and the nodes of every cluster pull from the registry
  and would each need the CA otherwise.

**Diagrams updated:** c2-containers.md (new section C2e, container table).
