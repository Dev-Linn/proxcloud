### Fixed

- **Machines are deleted again on pve-manager 9.2.30 and later: the platform runs its own build of the Proxmox
  provider v0.9.2** (`images.capmox` in the platform BOM; `deploy/capmox`, `.github/workflows/capmox.yml`,
  `internal/platformlife/capmox.go`). Cluster API Provider Proxmox v0.9.2 asks Proxmox whether a VM ID is still held
  before it stops and destroys the VM, and the go-proxmox client v0.8.2 inside the upstream image reads only the old
  answer (`VM <id> already exists`). pve-manager 9.2.30 answers `guest ID <id> is already in use`, so the provider
  retried every delete for ever: an upgrade that replaces machines failed with `rollout_stalled`, an apply that
  changes a machine size with `control_plane_timeout`, and a deleted tenant cluster kept its VMs (seen on pve-manager
  9.3.1). go-proxmox v0.12.0 reads both answers and no provider release carries it yet.
  - **The image.** `ghcr.io/mutex-solutions/proxcloud-capmox:v0.9.2-pc.1` is the provider v0.9.2 built from the
    upstream source of its release tag with the two commits of upstream pull request 978 (go-proxmox v0.12.0, a
    patch pinned by sha256) and `golang.org/x/net` v0.64.0 and `golang.org/x/text` v0.44.0, on the base image
    upstream uses. The build runs the upstream unit tests of the patched packages, both answers among them. A
    `proxcloud-capmox-v*` tag builds, scans, publishes once and attests it. The provider version stays v0.9.2 in
    the BOM, in the clusterctl inventory and in what an upgrade compares.
  - **A new platform** gets it from the clusterctl hook: the clusterctl image rewrites the image line of the
    provider's manifest, and its build fails if that manifest does not hold exactly one such line.
  - **An installed platform** gets it with the upgrade. The plan has a new row `images.capmox` of a new kind,
    `provider image`: the run sets the image on the Deployment `capmox-system/capmox-controller-manager` of the seed
    at the start of stage 7, before it replaces or deletes a machine, and of the platform cluster in stage 9, and
    waits for the new pod. No pod of a tenant restarts and no VM is touched; the row gives the way back by hand. A
    provider that does not come up ends the stage with the new code `capmox_swap_failed`. `images.clusterctl` is a
    `provider image` row too and no longer refuses an upgrade: the hook finds every provider at its version and
    installs nothing. A change of a provider version (`capi.*`) is still refused.
  - **The installer path** (`mode: split`) sets the same image on the mgmt and the services cluster in stage 50.
  - **Not published yet.** The three pins of the image (`images.capmox`, `capmox_image` in the installer's
    `versions.yml`, `CAPMOX_IMAGE` in `deploy/clusterctl/Dockerfile`) hold `pending` until a tag
    `proxcloud-capmox-v0.9.2-pc.1` has published it and a reviewed change pins its digest. Until then a run sets no
    image, the installer keeps the upstream one, the clusterctl manifest keeps the upstream line and
    `clusterctl.yml` publishes no image; a release tag refuses a `pending` pin. The BOM still pins
    `proxcloud-clusterctl:v1.14.4-1`, whose manifest names the upstream image.
  - **Not drilled on a lab**: the upgrade with the new row, a machine replaced and a tenant cluster deleted on
    pve-manager 9.3.1, and a provider image that cannot be pulled.
  - **Still by hand**: a platform on an earlier release, and a Remove of a platform that never ran this image
    ([the known issue](docs/managed-services.md#known-issue-old-machines-are-not-deleted-on-pve-manager-9230-and-later)).
