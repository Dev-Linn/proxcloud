### Added

- **Managed services: optional S3 gateway chart** (`deploy/charts/proxcloud-services-gateway`). Two HAProxy replicas
  serve one explicit path-style S3 hostname over TLS. The chart requires an existing TLS Secret, pins the HAProxy
  image at `docker.io/library/haproxy` 3.2.29 by digest, and takes the request limits from its defaults, matching the
  platform preview's values (image, address, TLS Secret and the two store namespaces). It requires a namespace
  separate from both stores and routes only to the tenant store. It limits requests and downloads, blocks
  administration paths, rejects chunked or lengthless uploads, overwrites forwarding headers and keeps administration
  off the tenant route. It is published from its own tag `proxcloud-services-gateway-v*` like the other charts, still
  renders nothing by default, is not in the platform BOM and changes no installation. Tested with local renders and an
  offline HAProxy check of the rendered configuration.
