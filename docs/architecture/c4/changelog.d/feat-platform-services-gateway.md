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
