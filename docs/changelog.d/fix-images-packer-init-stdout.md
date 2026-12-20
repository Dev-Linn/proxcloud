### Fixed

- **Template builds on a fresh runner keep their JSON manifest clean.** `images/build.py` sent `packer init` output to
  stdout, which the workflow writes into `manifest.jsonl`; on a runner without the Proxmox plugin cached, the line
  "Installed plugin …" broke the manifest step after a successful build. `packer init` now writes to stderr like
  `packer build`.
