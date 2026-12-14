### Changed

- **Managed services: S3 gateway input checks.** The internal chart preview checks the proposed path-style
  hostname, store capacities, TLS Secret name, pinned image and gateway address, including addresses still
  recorded for Argo CD or the sandbox proxy. It does not enable the gateway, change settings or reserve an address.
