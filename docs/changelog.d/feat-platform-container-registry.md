### Added

- **A platform run can build the container registry** (`spec.registry`): name, address, size and quota, a publicly trusted
  certificate that renews itself over Cloudflare or one you upload, the Check rows `registry-…` and a row in the plan
  ([details](docs/managed-services.md#container-registry)). **No release offers it yet**: the BOM does not name the chart, so a
  save that turns it on is refused with that reason.
- **Nothing changes on a site that updates.** No component, setting, firewall rule or Proxmox permission is added, and a
  platform without `spec.registry` is given the same objects as before.
- **The images cannot go by accident.** A registry that was built stays on; a Remove asks for the approval `delete the data`
  and names the functions that run its images; switching object storage off leaves them alone.
- A Cloudflare token of the registry's own: `PUT …/store-acme-token` takes `use: "registry"`. Without one it uses the S3
  gateway's.

### Changed

- **The release gate of sandboxes takes a machine whose firewall only lacks the opening for a registry.** The machine is
  closed tighter, never wider. So functions and sandboxes keep starting while a registry is opened to the machines one after
  the other. This holds for a sandbox registry of the installer too.
- **The fence gate looks twice before it refuses.** Settings that changed while it read the machines no longer stop sandboxes
  and cold starts for a minute.
