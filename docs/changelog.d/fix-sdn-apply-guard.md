### Upgrade notes

- **Network changes can be paused after the upgrade.** ProxCloud no longer applies the network while that would cut
  tenants off or activate somebody's unfinished edit. Look at two things on each Proxmox site before you upgrade:
  - **A leg on the platform bridge that was added by hand** (`ip addr add`, one-node sites whose platform network is a
    VLAN): run the node leg command of Managed services, step 3.
    Two other things read the same to Proxmox and pause too: an IPv6 address that the node took from a router
    advertisement on that VLAN, and a connected address added with `ip addr add` on a node that needs no leg.
    `docs/managed-services.md`, "The path from tenants to the platform", says how to end each.
    **If the installer built your services cluster (`mode: split`), the portal does not pause for such a leg**: run
    the command from that section, with your own values, before the next network change.
    **If the platform bridge has any other `iface` line, in `/etc/network/interfaces` or in any file of
    `/etc/network/interfaces.d`, neither the portal nor the installer sees such a leg**: Proxmox reports the state of
    one of them only. Run the command before anything applies the network.
  - **Pending changes in Proxmox**, on a node's network page or under Datacenter, SDN: apply or revert them (with a
    leg added by hand: revert them, or run the node leg command first).

  A node that does not answer, or that has not loaded the current SDN configuration, pauses them too.

  Until then creating, changing and deleting networks answers a `409`; running servers, clusters and databases are not
  touched. The provider's page says why. `config.network.applyGuard: "off"` on the provider switches the pause off.

### Fixed

- **A customer's network change no longer cuts tenant clusters and databases off a platform that was installed from the
  console** (#1167, `internal/cloud/pve/applyguard.go`). On a site whose services cluster the installer built the portal
  does not look for a leg. Every SDN apply reloads the network of all nodes, which removes an address that
  was added to a node by hand. The portal now refuses an apply while Proxmox reports such an address on the platform
  bridge, also when the change comes from another provider on the same cluster, and while a node cannot say whether it
  has one. Network create, delete and subnet actions, a project's teardown, the routed platform
  network and **Test the tenant path** (`409 tenant_leg`) check before they stage anything. The bridge is looked at only
  where a node may need a leg: a site whose tenant zone is a VLAN zone is not held up by its state. Not seen: a leg on
  a bridge that has any other `iface` line on the node (upgrade notes).
- **A customer's network change no longer activates somebody's unfinished edit** (#1167): a node's network edit, or a
  zone or vnet that was changed, or deleted by somebody else, in Proxmox's SDN pages and not applied. An apply commits
  all of it, for every customer. Not seen: staged edits of subnets, controllers and fabrics.
- **The installer asks too** before its own SDN applies, `make add-node` and the sandbox network of `make install`
  and `make upgrade`, and stops with the reason before it writes anything. It looks for a leg on
  `services.network.bridge` only: where that is empty, as on a site whose platform was installed from the console, it
  finds unapplied edits and no leg.
- **The operator sees the pause**: a red row on the provider's page and an item in the setup status, with the reason and
  the command to run; `config.networkChanges`, one alert line (`alert=network_changes_paused`) and the audit events
  `NETWORK_CHANGES_PAUSED` and `NETWORK_CHANGES_RESUMED`. The Check row `tenant-path` names a hand-made leg.
- **A slow network apply keeps its lock.** The lock ended after 3 minutes while the apply still ran, so a second one
  could start; it is now extended, and one apply is waited for 10 minutes at most. A client that disconnects during a
  network create or a subnet action no longer stops it half way. A network create whose apply has no known end is not
  followed by a second apply.
- **Setting a subnet's outbound internet to what it already is** no longer reloads the network of every node.
