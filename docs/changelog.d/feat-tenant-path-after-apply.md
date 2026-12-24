### Added

- **ProxCloud says when a network change has cut tenants off from the platform** (#1167). For some minutes after each
  network change that it applies, it looks every minute whether the workers of tenant clusters still report to their API
  servers. When none on a Proxmox node does any more, the provider's page shows a red row with the node and the command to
  run, the setup status has the item `tenantPath`, and there is one alert line (`alert=tenant_path_lost`) and one audit event
  `TENANT_PATH_LOST`, then `TENANT_PATH_RESTORED`. It also covers the legs that the pause of network changes does not see:
  on a bridge with another `iface` line, in a file, and on a site whose services cluster the installer built. It tells you
  one to two minutes after the loss and repairs nothing, and it needs a tenant cluster with a running worker on the node.
  Changes made by the installer or on Proxmox's own pages are not followed
  ([managed-services.md](docs/managed-services.md#after-a-network-change-the-test-of-the-path)). Not run on a lab.
