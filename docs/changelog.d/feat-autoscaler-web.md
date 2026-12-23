### Added

- **Autoscaling node groups in the two consoles.** *Client:* a node group has an **Autoscale** switch, in the create
  form and under **Edit node groups**. With it a minimum and a maximum replace the number of nodes. Switched off, a
  group starts from the nodes it has now, read again when the editor opens, so that applying it removes none. The
  warning about volumes on a host's local storage reads the two limits, and a cluster with an autoscaled group is read
  again once a minute. The list of clusters shows its number of nodes as `1–5 (auto)`. *Admin:* the same switch for
  `system`, `kamaji`, `dbaas` and the sandbox groups under **Managed services**, with what turning it on restarts.
  Addresses are checked at the maximum, and the review shows the memory at the maximum. Where the machines that run
  could not be read, switching off asks for the count. A save says nothing of autoscaling for a group that never had
  it (`web/client/src/pages/platform/KubernetesPage.tsx`, `web/admin/src/pages/platform/InstallSteps.tsx`,
  `model.ts`).
