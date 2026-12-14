### Changed

- **Managed services: pending storage claims.** An internal check compares both pending claims with the
  original creation receipts, the expected storage class and the named store namespaces. It rejects stale
  or swapped receipts and conflicting volumes. It does not provision, adopt or remove storage.
