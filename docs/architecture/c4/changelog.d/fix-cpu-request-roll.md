## 2026-12-25: hosted control planes take their CPU request one cluster at a time

**What changed**
- The cluster chart 0.3.1 writes its version on the Deployment of a hosted control plane, and lets the scheduler prefer another machine for the new
  API server of a cluster that has one.
- Component "Managed Kubernetes": one cluster of a provider at a time moves to another chart whose control planes request CPU
  (`internal/cloud/kamaji/chartturn.go`). `HoldChart` stands where `HoldApp` stood for the actions that pin the provider's chart, and the CSI gateway
  switch asks for the turn (`TakeChartTurn`) just before its first write. The state is the annotation `proxcloud.io/chart-turn` on the cluster's Application.
  A turn ends when Kamaji has gone through the generation of the TenantControlPlane that carries the new chart's version and says Ready, or after 15
  minutes. A second lock, one for each provider, covers the look at the others and the write; work under it ends when the lock is lost
  (`ShedLock.HoldWork`).

**Why**
- A pod with a CPU request gets many times the CPU of one without. API servers that started with one took it from those that served
  without: on three of seven test sites customer APIs were away for 10 to 56 seconds.

**Diagrams updated:** none, as no container and no edge changes. `c2-containers.md`: the row of the chart `proxmox-kamaji-cluster` (0.3.0 is published, 0.3.1
is the source). `c3-components.md`: the row "Managed Kubernetes".
