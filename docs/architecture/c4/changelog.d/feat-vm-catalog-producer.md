## 2026-12-11: PR #899 VM catalog producer (`vm-catalog.yml`)

**What changed**
- New container in C2c "Build and delivery": `vm-catalog.yml`, a hosted-only workflow that rebuilds the VM catalog
  from `images/vm_catalog/` on `main` and from registry reads it verifies itself (each image's own attestation by
  `vm-artifact-export.yml`, its contract files, its tag), pushes it to `ghcr.io/mutex-solutions/proxcloud-vm-catalog`
  (`v1-<serial>`, `v1-<serial>-bundle`, pointer `v1`) and signs it with its own build-provenance attestation.
- `vm-artifact-export.yml` gained the hosted job `catalog-refresh`: after `verify` succeeded it dispatches
  `vm-catalog.yml` with no data. The four existing jobs are unchanged.

**Why**
- A new image of a family the portal already supports should reach sites without a portal release. The signer is a
  workflow file of its own because a Sigstore certificate names the file, not the job, and the export workflow's
  `attest` job also signs a digest the self-hosted export job reports: portals trust `vm-catalog.yml` only.

**Diagrams updated:** c2-containers.md (C2c)
