### Upgrade notes

- **DNS servers set on an OS template now reach every server whose cloud-init data the platform writes** (refs #1259), on
  networks without DHCP: a server with a password, user-data or metadata, and on a provider with `metadata.vendorData`
  every new server, a load balancer's too. If you set any in Proxmox VE (the template's **Cloud-Init** tab, **DNS
  servers**), check that your customers' networks reach them: a load balancer that cannot resolve names stays in `BUILD`.
  The templates ProxCloud builds have none. An existing server keeps its DNS servers until it is rebuilt (which replaces
  its boot disk), or restarted after a public address was attached or detached. Then it gets those on its own
  **Cloud-Init** tab, if there are any.

### Fixed

- **A server whose cloud-init data the platform writes gets the DNS servers of its template** (refs #1259,
  `internal/platform/project/nocloud_pve.go`). On a network without DHCP the platform wrote the node's DNS servers there,
  while a server on Proxmox VE's own cloud-init drive (no password, user-data or metadata, and no `metadata.vendorData`
  on the provider) got the template's. With its outbound traffic filtered, such a server could resolve no name when the
  two differed, because port 53 was open to the template's DNS servers only. The order set on the template is kept.
  Without DNS servers on the template nothing changes, nor on a network with DHCP.
