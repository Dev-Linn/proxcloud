## 2026-12-21: allow-listed third-party chart moves in a platform BOM upgrade

**What changed:** no component, container or relation. Component "Platform installations": `Classify`'s
third-party rule is the table `thirdPartyMoves` (cluster, component and chart name): cert-manager on the seed and
the platform cluster, and on the platform cluster `cilium`, `cnpg` (`cloudnative-pg`), `kamaji`, `kamaji-etcd` and
`proxmox-csi` (`proxmox-csi-plugin`). Each moves as class `chart` in its wave under the rules of a chart of the
product, with values changed only by one sanctioned per-pair delta (`thirdPartyDeltas`), in a pair with no `seed`
or `machines` row; every other third-party chart is refused. A component marked `feature` of a chart on the
allow-list is added as class `added` (the third-party operator charts' path). The read check is
`TestThirdPartyMoveRenders` / `thirdPartyReads`.

**Why:** the BOM-upgrade step 2 moves the platform's third-party charts (Kamaji, kamaji-etcd, CNPG, proxmox-csi,
Cilium) in their own pin changes; before this change only cert-manager could move, and the plan refused any values
change. Each pin change adds its own allow-list row, read entry and, where needed, delta row.

**Diagrams updated:** none (no deployed component or relation changed)
