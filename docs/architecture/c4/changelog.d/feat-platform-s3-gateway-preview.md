## 2026-12-14: Platform lifecycle: S3 gateway chart inputs

**What changed**
- `platformlife.storeGatewayValues` builds an internal preview from the validated gateway and store roles,
  installation settings, site domain and a digest-pinned image. It returns the gateway namespace separately.
  The chart still supplies the disabled default and request limits.

**Why**
- The tenant backend cannot be inferred from the gateway namespace. A preview must not select a store by list
  order or reuse the address of a service whose previous assignment is still recorded.

**Diagrams updated:** none (no runtime caller, new infrastructure or change to the installation flow).
