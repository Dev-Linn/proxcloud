### Fixed

- **A server snapshot or protection that ends between two hourly charges is billed for the hour it started in**
  (#1126, refs #1109, `internal/cloud/server_addons.go`, `internal/cloud/repo.go`, `internal/cloud/inventory_repo.go`,
  `internal/cloud/billingresource/server.go`, `internal/cloud/billingresource/billingresource.go`,
  `internal/cloud/pve/{snapshot,protect,syncprovider,vm_inventory_data,vm_inventory_protection}.go`,
  `internal/cloud/providers/providers.go`, `internal/platform/project/cloud_writes_pve.go`,
  `internal/platform/billingjob/forecast.go`). Both are part of the server's row, so removing one also removed what it
  still owed. It is now archived when the row loses it, as a deleted volume is, and billed once; the last started hour
  of one that was charged before is billed too. A read of Proxmox that fails no longer drops them from the row, and
  neither does a request that writes the server's row late. A refresh that ends after the server's delete no longer
  brings its row back. Recording starts with the upgrade: issued bills and already rated periods stay as they are.
- **An old snapshot is no longer charged a second time when its server gets a new row** (#1126, #1141,
  `internal/cloud/server_addons.go`, `internal/cloud/billingresource/server.go`). After its VM got another hardware
  UUID, for example, a server has a new row, and its snapshots were billed on it again from their original dates. They
  are now billed there from when the new row was made; the time before stays on the old row's line. With an `hour`
  rule at most the started hour of the change is on both lines. With a `month` rule, which the default prices do not
  have, the rest of the month is still charged again on the new line, as for the server itself. A server that the
  portal takes over with old snapshots is billed for them from that moment, no longer from their own dates.
- **A server protection's bill line follows the time it runs, not the tag on the VM** (#1126, refs #1109,
  `internal/cloud/server_addons.go`, `internal/cloud/pve/protect.go`). A rollback, a restore or a changed tag no
  longer ends the line or moves its start. A protection seen again after its end, for example when its replication job
  was removed and made again by hand, is a new line: with an `hour` rule that hour can be on both lines, and with a
  `month` rule the new line is charged for the rest of the month, as for a volume deleted and made again. The upgrade
  changes no running protection: one on its server's row keeps its line and its start. A protection whose
  high-availability resource was removed in Proxmox after a completed sync is billed at the next charge, also while
  the server's data and the bill line say `syncing`; before, it was billed only once it was active again. One whose
  replication job has never completed a sync, a job made again by hand included, is not billed. When a server gets a
  new row, for example after its VM got another hardware UUID, its protection is billed from then on and no longer a
  second time from the date on the tag; a `month` rule charges the rest of the month again there too. A server deleted
  earlier this month while its protection read `syncing` after a completed sync owes the time from that protection's
  last charge to the delete, once. `docs/billing.md` lists the known limits.
