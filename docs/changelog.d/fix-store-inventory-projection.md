### Fixed

- **Managed services: volume inventory.** The Kubernetes reader now keeps the object store claim operation ID
  and the flags needed to distinguish a simple claim from one with an owner, selector, data source or pending
  node selection. It keeps no owner, selector or mount option details. This does not adopt or change volumes.
