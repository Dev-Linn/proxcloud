### Fixed

- **The sandbox chart's warming deny-all is a policy Cilium accepts** (#967, sandbox chart `0.2.6`,
  `deploy/charts/proxcloud-sandbox/templates/runtime.yaml`, `deploy/sandbox-cluster/network-policy.yaml`): the
  `sandbox-warming-deny-all` NetworkPolicy no longer has empty `ingress: []` / `egress: []` lists that Cilium rejects
  (#857); it denies with rules Cilium accepts. A platform takes the chart with the BOM that pins `0.2.6`.
