### Added

- **Platform BOM: the object store components** (`deploy/platform/platform-bom.yaml`). `objectstore` and
  `objectstore-internal` run `rustfs` chart 1.0.7 from its upstream repository (`https://charts.rustfs.com`, index
  digest `sha256:f4ae63a2…`; one entry added to `deploy/platform/charts-mirror.yaml`, licence Apache-2.0) in
  namespaces `store-tenant` and `store-internal`, group `system`, `stateful: true`, feature `objectstore`; the
  RustFS server image `ghcr.io/rustfs/rustfs:1.0.7@sha256:69bd3c4d…` is pinned as `images.rustfs` (the chart has no
  image digest field, so the renderer writes it into `image.rustfs.repository` and `image.rustfs.tag`); and
  `services-gateway` runs `proxcloud-services-gateway` 0.3.1 from `ghcr.io/mutex-solutions/charts` (digest
  `sha256:6bd17ee7…`) in namespace `platform-edge`, wave 3 after both stores. The stores are wave 2, after `cilium`
  and `proxmox-csi` (wave 1), so the run's prerequisite rule holds. A platform without `spec.objectStore` renders
  none of them (`BOM.For`), and `Validate` now accepts a pinned `rustfs` chart from either the mirror or its
  upstream repository. An upgrade adds the three components to an installed platform as class `added` rows, rendered
  only with `spec.objectStore` enabled: no pod of a tenant restarts and no machine is replaced.
