### Fixed

- **A run that changes the size of the platform's machines ends when they are replaced** (#1198): after a change of
  cores, memory or disk of a node group, the run was recorded as succeeded a few seconds later, before a machine was
  replaced. A machine that could not be built, for example because its node had no memory for one more, was never
  reported, and the group kept the old size. The run now waits until ArgoCD has synced the settings and every machine
  has the new size, and fails with the reason when Proxmox refuses a replacement (stage `cluster`). Setting the old size
  again and applying is the way back.
