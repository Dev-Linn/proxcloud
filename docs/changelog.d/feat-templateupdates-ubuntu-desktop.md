### Added

- **Template updates: the Ubuntu desktop lines, portal side** (#976, port of #887,
  `internal/templateupdates/family.go`, `docs/template-updates.md`). The portal now checks the built-in packages
  `proxcloud-vm-ubuntu-2404-desktop` and `proxcloud-vm-ubuntu-2604-desktop` beside the server lines, so the signed
  catalog and the discovery can surface them and the import smoke test maps each to its Ubuntu release. A desktop
  has no Kubernetes line: the artifact contract and the tag parser refuse that variant for it, and `pve.DefaultUserOf`
  keeps `ubuntu` for the slug. The packages appear only after the images are built and published from `main`.
