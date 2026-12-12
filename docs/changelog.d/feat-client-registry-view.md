### Added

- **Console: read-only container registry components** (`web/client/src/pages/registry`). The view shows repositories,
  each tag's full digest, size and push time, and project storage against quota. It is tested with local fixtures only;
  there is no console route or navigation entry until the registry provider is available.
