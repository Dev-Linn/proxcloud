### Added

- **VM catalog: a signed list of the published VM images, produced on `main`** (#899, `.github/workflows/vm-catalog.yml`,
  `images/vm_catalog.py`, `images/vm_catalog/`, `docs/vm-catalog.md`). A new hosted-only workflow rebuilds
  `catalog.json` from `images/vm_catalog/entries.json` and `withdrawn.json` and from the registry, verifies each image's
  own attestation (exact signer identity, subject name and digest), its contract files and its tag, and publishes the
  catalog to `ghcr.io/mutex-solutions/proxcloud-vm-catalog` as `v1-<serial>` with its Sigstore bundle as
  `v1-<serial>-bundle`, signed by a build-provenance attestation of `vm-catalog.yml`, then moves `v1`. It takes no
  input, refuses a re-run and a commit that is no longer the head of `main` (at the start and right before signing),
  refuses a tree older than the published catalog, and publishes no new serial for an unchanged catalog. It runs every
  six hours, by hand, and after each successful export: `vm-artifact-export.yml` gains a hosted `catalog-refresh` job
  that only dispatches it. The first catalog lists the eight published packages (`debian-13-desktop`, `cachyos` and
  `cachyos-desktop` as preview) and withdraws the ten Ubuntu 26.04 digests of the orphan-file known issue. No portal
  reads it yet; the owner makes the package public after its first run.
