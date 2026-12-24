### Upgrade notes

- **Only for projects on two or more Proxmox providers:** a script that names a server by its VM number (`serverId`:
  `"101"`) without `x-service-id` or `?serviceId=` now gets a `400` from a volume or image create, `ATTACH` and
  `DETACH`. Send the `id` of the server's row, or name the location. `ATTACH` and `DETACH` with a server of another
  location answer `409` (`docs/api.md`). Reload console pages that were open during the upgrade: until then they send
  the number. With one Proxmox provider nothing changes.
- **Look at the volumes and images of projects that already use two Proxmox providers.** A volume made for a server of
  one location may be on the server with the same number in the other, and an image may be of that server. This version
  does not move them. A volume cannot move between clusters: make a new one on the right server and copy the data.
- **Two Proxmox clusters that share one backup store:** backups made before this version do not say which cluster made
  them. Both clusters still list them for their server of that number, and deleting either server deletes them. Give
  each cluster a store, or a Proxmox Backup Server namespace, of its own (`docs/cloud-integration.md`).

### Fixed

- **A volume, an image or a detach no longer reaches the server with the same VM number on another Proxmox cluster**
  (`internal/platform/project/cloud_writes.go`, `internal/platform/project/cloud_writes_pve.go`). Every cluster numbers
  its VMs from 100. In a project on two of them, a volume created for server 101 of the second, or attached to it, could
  land on server 101 of the first, and an image of it could be a copy of that server. Other customers' servers were not
  reachable. A volume and an image are now made where the named server is, and the id of a server's, network's or
  security group's row in another location is refused with the reason.
- **The customer console shows a server the volumes and images of its own location**
  (`web/client/src/pages/storage/VolumesPage.tsx`, `web/client/src/pages/servers/ServerDetailPage.tsx`,
  `web/client/src/pages/servers/CreateServerPage.tsx`,
  `web/client/src/pages/network/LoadBalancersPage.tsx`). A server's page showed the disks of the server with the same
  number in the other location, with a **Detach** button, and offered that location's images for a rebuild. A server's
  volumes and images, the server names on the **Volumes** page, the servers a load balancer can take as members and the
  project's own images for a new server now go by the location. The lists of networks, security groups and SSH keys still show
  every location. The API refuses a network of another location.
- **A new backup names the Proxmox provider that made it** (`internal/cloud/pve/backup.go`), so on a store that two
  clusters share, a server no longer lists, restores or deletes such a backup of the other cluster's server with the
  same number.
