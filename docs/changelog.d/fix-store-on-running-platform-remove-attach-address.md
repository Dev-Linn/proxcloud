### Upgrade notes

- **Do not use Remove on a `v0.16.0` platform with object storage before the portal is upgraded.** `v0.16.0` deletes
  the disks of both stores, with every bucket, object and database backup, without the `deleteData` approval its
  documentation asks for. The upgrade itself changes nothing on the platform. After it a Remove of such a platform is
  `409 object_store_preserved` unless the request carries `deleteData: "delete the data"`; the admin page asks for the
  phrase and sends it. A Remove that `v0.16.0` started and the new portal resumes stops with the same code before it deletes
  anything more: start it again with the approval if the data may go.
- **Object storage enabled on a platform that already runs is now attached to projects.** The first apply that
  registers its provider applies `spec.tenants.attach`; with `all`, every existing project gets it. The other
  providers are not attached again, and a site that had object storage in its first install under `v0.16.0` is not
  attached twice.

### Fixed

- **A Remove no longer deletes the object stores without the approval** (`internal/platformlife`:
  `objectstore_preserve.go`, `job.go`, `runner.go`, `remove.go`). Once a run had completed the pair, a Remove without
  `deleteData` went through. Any store record (claim journal, component, volume, admin check, certificate state) now
  refuses it when the run starts and again whenever a run is picked up. A store volume that no run recorded stops it
  before anything is disabled or deleted. An ordinary apply or upgrade of a completed pair needs no approval, as
  before.
- **The object storage provider is attached on a running platform** (`cluster.go`). The choice was applied only when it
  differed from the one applied to the two other providers, so a later enable attached nothing. It is recorded apart in
  `status.objectStoreAttach`.
- **A gateway address that something else has is refused** (`objectstore_gateway_values.go`). A save refuses the address
  of ArgoCD or sandbox-proxy, in either direction. The new Check row `object-store-address` fails when another
  LoadBalancer Service of the platform cluster has the address, and a run stops before it creates the claims. A clash
  that `v0.16.0` stored does not stop a save of other settings; the Check names it.
- **A volume that is not CSI no longer stops the first enable** (`internal/cloud/kamajik8s/volume_inventory.go`). One
  NFS or hostPath volume anywhere in the platform cluster ended the run. Only a volume of a store namespace, or one
  of the class `std` without an owner, does now.
- **The plan shows the first enable of object storage** (`plan.go`) as the change `object-store`, until an apply has
  finished with it.
