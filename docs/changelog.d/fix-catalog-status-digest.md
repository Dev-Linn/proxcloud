### Fixed

- **The catalog status reports the digest of the catalog it shows** (#985, #984, `internal/templateupdates`): in
  `pinned` mode, a pin below the serial a previous `follow` run stored keeps the high-water mark, and
  `GET /api/v1/admin/template-updates/catalog` paired the pinned serial with that other catalog's digest. The verified
  document now carries its own manifest digest; the registry and the last-good answers report it.
