## 2026-12-24: A project whose VMs cannot be proved waits alone in the metering pass

**What changed**
- The Proxmox state sampler (`internal/cloud/syncjob/pve_meter.go`, `meterSampled`) keeps the projects a pass could not
  prove in `meterState.unproved` (name, last good sample, last try, cause) and moves the provider's heartbeat when it
  proved at least one. A pass that proves none is a failed sample of the provider, as before.
- The staleness policy judges each resource by its project (`cloud.MeterState.ProjectStale`): the provider's heartbeat
  or the project's own last good sample older than 30 minutes writes the interval off. Alert, audit events and the
  30 minutes are the same, once for each project (`alertWaits`).
- A project's VM proof (`internal/cloud/pve/vm_inventory.go`) compares its own pool between two reads of the page, not
  every VM of the cluster, and the sampler's proof accepts the locks `backup`, `snapshot` and `snapshot-delete`. The
  full sync and the address release accept no lock and the release still compares every VM. A row retired because another
  pool's VM holds its number compares that VM too, and reads its config again.
- The sampler archives the disks of a VM it proved gone or replaced (`retireGoneDisks`, `GoneDisks`).
- `meterState.unobserved` keeps the stale times that are over. They go to the rating engine as `unobserved` on the billing
  resource (`pkg/billingapi`): a charge leaves out each unit after the watermark that ended in one.
- The sampler keeps the heartbeat of a disabled provider (`meterDisabled`): it is billed at its last known state, so its
  time is neither announced nor kept as written off when it is enabled again.
- A charge asks for the state at its own time (`ProjectStale` reads `unobserved` too), so one that runs late answers as one
  on time. A project that is not rated is judged at its stop (`billingjob.billingResources`), as its deletion judged it.
- A good sample announces a provider outage no failed sample had announced yet (`alertStale`).
- `GET /admin/service/{id}` answers `meteringWaits`, shown on the provider's page.

**Why**
- One locked VM or one offline node failed the whole provider's sample, and after 30 minutes stopped the billing of
  every customer on it. The proof is one project's, so its failure is too.

**Diagrams updated:** `c3-components.md` (rows Proxmox state sampler and Staleness policy).

**Files:** `internal/cloud/meter.go`, `internal/cloud/syncjob/{pve_meter,job}.go`,
`internal/cloud/pve/{vm_inventory,vm_inventory_data,vm_inventory_ip,syncprovider}.go`,
`pkg/billingapi/resource.go`, `internal/platform/pricing/{resource,apiadapter,bill_build}.go`,
`internal/platform/billingjob/billingjob.go`, `internal/platform/admin/{handler,pveadmin}.go`,
`web/admin/src/pages/system/CloudProviderDetailPage.tsx`,
`web/admin/src/pages/system/CloudProvidersPage.tsx`, `docs/billing.md`, `docs/vm-inventory-safety.md`,
`docs/api.md`, `docs/data-model.md`.
