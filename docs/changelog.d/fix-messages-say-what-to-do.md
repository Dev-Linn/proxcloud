### Fixed

- **A GPU server that no GPU can be found for says why.** When the provider's API token has no right on `/mapping/pci`,
  Proxmox leaves the PCI mappings out of its answer without an error, and every create of a GPU server answered "No
  capacity available". The customer now reads that the GPU model is not set up correctly on this site and whom to ask. The
  API log names the mappings and the right to grant (`Mapping.Audit` and `Mapping.Use` on `/mapping/pci`), and
  **Test connection** of the provider warns about it (`gpu-mappings`) when `config.gpus` is set
  ([Proxmox permissions](docs/proxmox-permissions.md)).
- **The event on a Kubernetes Service says that the load balancer's image is missing.** It said "Unknown image" when the
  image of `config.lbImage` was not in the image catalog. The customer now reads that only the operator can add it, and the
  API log names the image and the setting. A load balancer created by hand answers the same.
- **A database that waits for room no longer promises that a smaller size helps.** The database nodes may be growing at that
  moment, or may have no more room where this instance has to run. The text now holds in both cases, and
  [the guide](docs/managed-dbaas.md#troubleshooting) tells the operator how to see which it is.
