## 2026-12-19: Patched CAPMOX image (`capmox.yml`, `images.capmox`)

**What changed**
- New container in C2c "Build and delivery": `capmox.yml`, a hosted-only workflow that builds `proxcloud-capmox`
  (`deploy/capmox`) from the upstream source of cluster-api-provider-proxmox v0.9.2 with the two commits of upstream
  pull request 978 (go-proxmox v0.12.0), scans it with the Trivy gate, pushes it once per `proxcloud-capmox-v*` tag
  to `ghcr.io/mutex-solutions/proxcloud-capmox` and signs it with its own build-provenance attestation.
- The platform BOM names that image (`images.capmox`). The provider manifest inside `proxcloud-clusterctl` is
  rewritten to it at build time, and a platform run sets it on the Deployment `capmox-system/capmox-controller-manager`
  of the seed (stage 7) and of the platform cluster (stage 9): `internal/platformlife/capmox.go`, with one new call
  of the Kubernetes client (`SetContainerImage`). No new credential and no new network path: the run uses the seed
  and platform cluster access it already has, and both clusters pull the image from GHCR as they pull the others.

**Why**
- The upstream v0.9.2 image links go-proxmox v0.8.2, which does not read the answer pve-manager 9.2.30 and later give
  for a held VM ID, so the provider never deletes a machine there and every roll stalls. No upstream release carries
  the fix yet, and this product does not change the provider version of an installed platform, so the same version
  is built here with the fixed client.

**Diagrams updated:** c2-containers.md (C2c)
