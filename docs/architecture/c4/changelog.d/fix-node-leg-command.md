## 2026-12-22: The node leg command (#1167)

**What changed**
- `GET /admin/setup/proxmox-script?installation=<id>&leg=<address or empty>` (`internal/platform/admin/pveadmin.go`)
  answers the root command that gives a Proxmox node an address of its own on the platform bridge and keeps it over
  network reloads. `platformlife.Installation.LegScript` (`nodeleg.go`) reads the SDN zones and vnets with the portal
  token and refuses a layout or an address the command is not for; `pve.LegScript` (`legscript.go`) writes the script.
- The script stops before any change where `arp_ignore` would leave a `/32` unanswered, and where a leg file that it
  would replace holds a line that is no part of the leg, where another file holds a part of a leg, and where another
  policy rule uses table 140. Every network reload puts the leg's SNAT rule first in `POSTROUTING` again. The undo stops on a read that fails and on a file that is not as the command wrote it.
- Step 3 of the Managed services page shows it (**Node leg command**).
- No new container, credential or connection: the operator runs the command, the portal holds no root access.

**Why**
- The leg was a set of commands in the docs that every SDN apply undid, so a customer's new network cut every tenant
  cluster and database off the platform.

**Diagrams updated:** none.
