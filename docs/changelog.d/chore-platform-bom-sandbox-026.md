### Upgrade notes

- **The platform BOM pins sandbox chart 0.2.6** (#857, `deploy/platform/platform-bom.yaml`). Component `sandbox` moves
  to `proxcloud-sandbox` 0.2.6 by the digest its tag `proxcloud-sandbox-v0.2.6` published
  (`sha256:159131c6acf9e533e7ce28a246ee189efae63530d45bf34ef98e0edfe23f928a`), with
  `upgradeFrom: ["0.1.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5"]`. A chart reaches a platform only through the
  BOM that pins it, so this pin is what brings the fixed `sandbox-warming-deny-all` policy to a managed platform.
  - **The upgrade plan.** Where a run built sandboxes the row `workload/sandbox` now ends at 0.2.6 (class `chart`;
    wave 4 with placement `shared`, the add-on's version of `pc-sandbox` with `separate`), from 0.2.5 (0.15.0-rc.2 to
    0.15.3), 0.2.4 (0.15.0-rc.1), 0.2.3 (0.14.3), 0.2.2 (0.13.0-rc.2 to 0.14.2), 0.2.1 (0.13.0-rc.1) or 0.1.0 (0.12.0).
  - **What the apply changes.** From 0.2.5 the chart changes one object: the CiliumNetworkPolicy
    `sandbox-warming-deny-all` gains one empty ingress and one empty egress rule in place of the empty lists Cilium
    rejects (#857). ArgoCD updates the policy in place; no pod is restarted, no sandbox ends and no machine is replaced
    (`TestSandboxChartMoveFrom025ChangesOnlyTheWarmingPolicy`, on the charts as published). From 0.2.2, 0.2.3 and 0.2.4
    the move also replaces `sandbox-proxy` one replica at a time (with its drain) and rolls `node-setup` one node at a
    time with the new runtime image, and from 0.2.2 adds the prepull Role and RoleBinding of 0.2.3; from 0.1.0 and
    0.2.1 it replaces `sandbox-proxy` as 0.2.2 did (`TestSandboxChartMoveFrom022To024ChangesOnlyTheImages` and the move
    tests before it). Not run on a cluster.
