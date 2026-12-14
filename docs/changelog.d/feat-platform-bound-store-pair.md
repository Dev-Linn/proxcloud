### Changed

- **Managed services: storage checks.** An internal comparison now distinguishes two newly bound store
  volumes from pending, partial or conflicting records. It checks the volume identities, requested sizes and
  placement against separate creation results. It cannot attach, adopt or delete a disk.
