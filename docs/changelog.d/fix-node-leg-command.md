### Upgrade notes

- **One-node sites whose platform network is a VLAN: run the node leg command before your next network change.** A leg
  added by hand with `ip addr add` is removed by every network reload in Proxmox, including the one a customer's new
  network causes. Tenant clusters and databases then lose the platform. This release pauses network changes while it
  sees such a leg. Run the command also if you wrote the file `/etc/network/interfaces.d/pc-tenant-leg`, by hand or
  from our earlier docs: the console cannot see that form, and the form of the docs drops single connections at each
  reload. And run it if a leg was added by hand and the same bridge has any other `iface` line, in
  `/etc/network/interfaces` or a file of `/etc/network/interfaces.d` (for an IPv6 address, say): Proxmox then reports
  nothing, so **nothing is paused and the next network change removes the leg**.
  **Managed services**, step 3, shows the command; leave the address empty. It keeps the address the node has, so
  `allowedCidrs` stay valid. Your file is moved to `/etc/network/pc-tenant-leg.replaced`. If you put those lines in a
  file of another name or on a `dummy` interface, the command stops and says which file to move away first. In our
  tests no connection failed while it ran; choose a quiet moment all the same. If the file holds anything besides the
  leg (an IPv6 address, a route of your own), the command stops and names the lines to move to another file, below a
  line `iface <bridge>` of their own. It also stops, and changes no setting, where the kernel setting `arp_ignore` is 2
  or 8: the leg becomes a `/32`, which such a node does not answer for.
- **A site whose services cluster the installer built (`mode: split`)**: the portal does not look for a leg there, does
  not pause for one, and shows no node leg command. If a leg was added by hand, take the command from
  `docs/managed-services.md`, "The path from tenants to the platform", put your own values into it, and run it before
  the next network change.
- **A node that gets a leg for the first time**: the platform then sees the leg as the source of all tenant traffic
  through the node, also from subnets with SNAT off. Add the leg (`/32`) to the `allowedCidrs` of the databases first.
  Every tenant of the site passes that filter; password and TLS separate them. Then test the tenant path: the command
  sets the leg up and opens no connection, and another policy rule of the node can still send tenants elsewhere.
- **A node with NAT rules of your own**: the leg's SNAT rule must come before any wider one. Every network reload now
  puts it first again. A rule that a service, or the hook of an interface that comes up later, inserts after that still
  wins: look after a reload, as `docs/managed-services.md` says under "To know". The command stops, and names the rule,
  where a rule of yours lets some tenant traffic on this bridge pass without NAT or with another source.

### Added

- **The node leg command** (#1167): `GET /admin/setup/proxmox-script?installation=<id>&leg=<address or empty>` and
  **Node leg command** in step 3 of Managed services. A root command, made for the site, that gives a node an address
  of its own on the platform bridge, so that tenant clusters and databases reach a platform network that is a VLAN
  behind the site's router. It can be run again, takes over a leg made in any of the earlier forms without closing the
  path, brings back one that a reload has taken away unless its address is in use now, and stops without a change where
  the node has a connected address on that bridge (it says when one SNAT rule is enough), where `arp_ignore` would
  leave the leg unanswered, where a leg file holds a line that is no part of the leg, where another file holds a part
  of a leg (it names the lines), where another policy rule uses routing table 140, where the address expires, or where
  what it finds does not say clearly which address is the leg. It touches nothing else on the bridge. Its undo removes
  the file first and then every copy of the SNAT rule. It stops where the file is not as the command wrote it, where it
  would take somebody else's rule or route along or where it cannot read the node's addresses, rules or routes. It
  names what it could not remove. The API refuses the command (`400`, with the reason)
  for a layout or an address it is not for.

### Fixed

- **The node's leg stays over network reloads and reboots** (#1167, `internal/cloud/pve/legscript.go`). The docs gave
  commands whose address the next SDN apply removes, and a file that deletes and adds the address at every reload. The
  leg is now a `/32` in a file of `/etc/network/interfaces.d`, which a reload leaves alone. `docs/managed-services.md`
  has the command and its undo in place of both older forms. CI runs them on Proxmox's own ifupdown2 (`TestNodeLeg`).
