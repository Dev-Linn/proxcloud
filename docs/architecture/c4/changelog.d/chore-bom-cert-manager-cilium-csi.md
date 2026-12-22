## 2026-12-22: the platform BOM moves cert-manager, Cilium and proxmox-csi

**What changed:** no component, container or relation. The platform BOM pins cert-manager v1.21.4 (seed and platform
cluster), Cilium 1.19.12 and proxmox-csi-plugin 0.5.17 from the chart mirror, each with the version of the 0.16.0 BOM in
`upgradeFrom`, and the installer's `versions.yml` follows. In component "Platform installations" the plan's row of a Cilium or
proxmox-csi move says what restarts (`thirdPartyRestarts`), and a chart whose installed version is not in `upgradeFrom`
names the versions it moves from. `TestThirdPartyMoveRenders` also refuses a changed immutable field.

**Why:** proxmox-csi 0.5.17 stops formatting a disk that is not ready; Cilium 1.18 to 1.19 is the one minor step
upstream allows on the way to a version that lists Kubernetes 1.36; cert-manager v1.21.4 is a security patch. The BOM keeps
the Kubernetes pins of 0.16.0 because a third-party chart moves only in an upgrade that replaces no machine. Cilium needs no
values delta: `upgradeCompatibility` changes nothing in the render.

**Diagrams updated:** none (no deployed component or relation changed)
