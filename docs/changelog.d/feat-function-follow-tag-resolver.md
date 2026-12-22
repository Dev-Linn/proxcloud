### Added

- **Functions: the job that follows image tags** (`functionFollow`, every 30 seconds; not offered yet). It reads the
  digest of each followed tag on `docker.io`, `ghcr.io` and `quay.io` and rolls the function out by digest when the
  tag moved. It connects to fixed addresses of these three registries only, without credentials, and never for a
  function with `registryAuth`. A read that fails changes nothing. Work per run, retries of an image that does not
  start and requests to a registry that answers `429` or `5xx` are bounded. No route lets a function follow a tag yet,
  so a run asks no registry.
