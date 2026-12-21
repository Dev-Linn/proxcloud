## 2026-12-19: the platform BOM pins sandbox chart 0.2.6 (#857, no new element)

**What changed:** no component, container, route or relation. `deploy/platform/platform-bom.yaml` pins
`proxcloud-sandbox` 0.2.6 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4, 0.2.5) by the digest its tag published.

**Why:** 0.2.6 changes only the warming deny-all policy, whose empty rule lists Cilium rejected; a chart reaches a
platform only through the BOM that pins it.

**Diagrams updated:** `c2-containers.md`: the chart label names 0.2.6, and the row of `proxcloud-sandbox` says 0.2.5 is
pinned by the BOMs of 0.15.0-rc.2 to 0.15.3 and 0.2.6 by the BOM of `main`.
