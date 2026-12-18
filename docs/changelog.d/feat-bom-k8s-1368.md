### Changed

- **The platform bill of materials moves to Kubernetes 1.36.8 and kube-vip v1.3.2**
  (`deploy/platform/platform-bom.yaml`, `installer/playbooks/group_vars/all/versions.yml`).
  `kubernetes.version` 1.36.6 to 1.36.8 with its node image
  `ubuntu-2604-k8s-1.36.8-20261216002352-6d27c72c6094`, `seed.k3s` `v1.36.6+k3s1` to `v1.36.8+k3s1` (binary
  sha256 `6f549a6b19f92a3626de9490ac63ae5286504e42de05aca58de85a7d95ac0ae8`; the install script is byte-identical
  to the 1.36.6 tag's) and `images.kubeVip` v0.8.9 to v1.3.2, which moves only together with the node image.
  Every upgrade to it replaces the platform cluster's machines and the seed's k3s, from every kept BOM (all on
  1.36.6 or 1.35.10). Because a move replaces machines, the pair gate lets no third-party chart move with it:
  the 12 kept BOMs that pin cert-manager v1.20.2 (0.8.0 to 0.10.1 and their candidates) are refused outright
  (`409 upgrade_refused` on both cert-manager rows: the three on Kubernetes 1.36.6 upgrade to 0.10.2 or 0.15.3
  first, the nine on 1.35.10 to 0.10.1 and then to 0.15.3, then to this one); the other 32, from 0.10.2-rc.1 to 0.15.3, already pin v1.21.3 and cert-manager stays where
  it is. The installer stays on v0.8.9 for its services cluster's static pod (its
  pin the chart default renders and its own test compares) and on 1.35.10 for k3s and `services.k8s_version`;
  the chart `proxmox-kamaji-cluster` is not bumped, the platform render passes the BOM's kube-vip image, and
  `TestBOMMatchesInstallerVersions` no longer compares `kube_vip` with the BOM's tag. A lab drill
  upgraded a platform from the 0.15.3-rc.1 BOM: the seed API missed 2 s, the platform API VIP 57 s while its one
  control plane machine was replaced, and no other unit had a gap
  ([docs/managed-services.md](docs/managed-services.md#upgrade-to-kubernetes-1368)).

### Upgrade notes

- **On pve-manager 9.2.30 and later a run that replaces machines stalls at each old machine** (the old machine
  `Deleting`; an upgrade fails with `rollout_stalled`, a size change with `control_plane_timeout`): Cluster API
  Provider Proxmox v0.9.2 does not read pve-manager 9.2.30's answer for a held VM id and never destroys the VM. Destroy each old VM by hand after the checks in
  [docs/managed-services.md](docs/managed-services.md#known-issue-old-machines-are-not-deleted-on-pve-manager-9230-and-later),
  then Retry. Seen on a lab drill on pve-manager 9.3.1.
