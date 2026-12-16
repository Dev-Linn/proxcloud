### Fixed

- **A Compose install can choose the VM catalog mode** (#987, #986, `deploy/compose`): `compose.yaml` did not pass
  `PROXCLOUD_TEMPLATE_UPDATES_CATALOG` or its digest to the API, so every Compose install ran `follow`. The optional
  `.env` keys `TEMPLATE_UPDATES_CATALOG` (`follow`, `pinned`, `off`) and `TEMPLATE_UPDATES_CATALOG_DIGEST` now reach
  it, an exported shell variable of either name does not, and the README says how (Helm: `api.extraEnv`).
