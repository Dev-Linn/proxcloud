## 2026-12-25: The size of a bucket is read on every store and billed for the hours it had it

**What changed**
- The services sync (`internal/cloud/syncjob/job.go`) reads a store registered by a managed-services run: the switch
  `object-store` counts in any region of the provider's row, not only under the signing region (`ObjectStoreEnabled`).
- The sync only reads the store. It no longer writes the project's policy when a bucket is gone
  (`internal/cloud/client/objectstore_rustfs.go`).
- `providers.Reconcile` archives only rows that were there before it read the cloud's list, for every type without an
  inventory proof of its own.
- The billing resource (`pkg/billingapi`) has the optional field `past`, the values from before each of its last changes.
  `pricing.ChargeResource` bills the units before a change at them. The bucket sets it, and `variableRate`.
- The external charge path posts a resource with `variableRate` alone.

**Why**
- The sizes of the buckets of such a store stayed old and its storage was billed too low. Reading them must not bill the
  hours before at the new size, nor take away a bucket that is created while the sync runs.

**Diagrams updated:** `c3-components.md` (row Billing resources), `c4-code.md` (row `ChargeResource`).

**Files:** `internal/cloud/syncjob/job.go`, `internal/cloud/providers/providers.go`,
`internal/cloud/client/objectstore{,_ceph,_rustfs}.go`, `internal/cloud/billingresource/bucket.go`,
`internal/platform/externalservice/externalservice.go`, `internal/platform/pricing/{charge,resource,apiadapter}.go`,
`internal/platform/billingjob/{forecast,remote}.go`, `pkg/billingapi/resource.go`.
