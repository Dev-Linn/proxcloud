### Upgrade notes

- **Storage bills change to the real size** on a site whose object storage was installed from the page **Managed
  services**, unless its region key is `us-east-1` (a new site has `pve`). Up to this version the size of a bucket there
  changed only when somebody opened or changed it in the portal, so data written with an S3 client was often not billed.
  From the upgrade on the sync, which runs every 15 minutes, reads the sizes. A bucket gets its real size at the first
  run that can read it, and the charges after that use it. Most bills rise and credit is used up faster: tell customers
  with much data before the upgrade. Nothing to set. Ceph RGW, a store the installer registered and a store that is
  switched off on its **Services** tab are read, or not read, as before. A row edited by hand
  with several regions, off under its signing region and on under another one, is read from now on. A disabled provider
  of Managed services is not read, unless the region key is `us-east-1`: that store is read as before.
- **With a price by the hour, as the default price plan has, or by the minute, the time before that first read is billed
  at the size the portal had until then**, not at the new one. This is what the built-in billing engine does. A separate
  rating service (`PROXCLOUD_BILLING_PROVIDER=external`) must know the new field `past` of a billing resource, or it bills
  the hours since its last charge, for a bucket the portal had always seen empty the month so far, at the new size.
- **With a price by the month**, the running month is charged at the new size when that is higher. A smaller one takes
  nothing off what was charged.
- **A bucket that shrank a lot in the running month, on any object store, is billed on.** Its line had stopped at a month
  of the smaller size. The first charge after the upgrade adds the hours it stood still, at the size the portal has.

### Fixed

- **The buckets of a store installed by Managed services are synced** (`internal/cloud/syncjob/job.go`,
  `internal/platform/externalservice/externalservice.go`). The store signs with the region `us-east-1`, and its switch
  is stored under the site's own region key. The sync looked for the switch under `us-east-1`, took the store for
  switched off and never read it. It now asks whether object storage is on in any region of the provider.
- **Hours and minutes are billed at the size a bucket had in them** (`internal/cloud/client/objectstore.go`,
  `internal/cloud/billingresource/bucket.go`, `internal/platform/pricing/charge.go`), on every object store. With a price
  by the hour, the first charge that saw data in an empty bucket billed all hours of the month since it was created, at
  the new size, and so did the first charge after some were missed. A quota or a fee per bucket is owed for those hours as
  before. The month-end forecast counts the same way.
- **A bucket that shrank is no longer free for the rest of the month** (`internal/cloud/billingresource/bucket.go`), and
  the hours it was small are not billed at the larger size when it grows again.
- **A sync no longer takes away a bucket that is created while it runs** (`internal/cloud/client/objectstore_rustfs.go`,
  `internal/cloud/providers/providers.go`). When another bucket of the project had been deleted past the portal, it wrote
  an older list over the project's policy, and the new bucket could not be reached. It could also archive the new
  bucket's row, or that of another new resource, which came back under another id.
- **An answer of the object store that is cut off no longer counts as "no buckets"**
  (`internal/cloud/client/objectstore_ceph.go`). The sync archived every bucket of the project; now it keeps them and
  reads again at the next run.
- **The project dashboard shows the S3 endpoint of a store installed by Managed services**, with the region to sign with
  (`internal/platform/project/cloud_reads.go`, `web/client/src/pages/Dashboard.tsx`). An object storage location of
  `GET /api/v1/project/{id}/resource-types` has the new field `s3Region` beside `s3Endpoint`: use it, and not `region`,
  to sign requests.
