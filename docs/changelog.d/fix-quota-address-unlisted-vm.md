### Fixed

- **A load balancer VM that Proxmox does not list yet is not taken for deleted** (#1205,
  `internal/platform/project/cloud_lb_pair_pve.go`, `internal/cloud/pve/write.go`). When the database refused the row of a new
  appliance and the list of VMs lagged the clone, the clean-up gave back its quota and its private address, and the VM ran on.
  The clean-up now waits up to 30 seconds for the list, and only a free VM id counts as deleted. Until then the quota and the
  address stay held, and the load balancer stays, in `ERROR`, as the way to remove the VM: deleting it answers `409` and
  gives nothing back while Proxmox neither lists that VM nor says that its id is free.
- **An image with a larger disk than its setting says counts in full in the `diskGb` quota** (#1205,
  `internal/platform/project/cloud_writes_pve.go`). A template pinned by VM id and node without `minDiskGb`, or with one that
  is too low, counted the flavor's disk while the server got the template's larger one. The image list now states the
  template's disk, so the console offers it as the default and the minimum, and a create reads it again. A root disk smaller
  than the image is refused with the size it needs, and so is a rebuild with an image that does not fit the server's disk.
- **A server can be rebuilt with the image it was made from when the image's disk is no whole number of GiB** (#1205,
  `internal/platform/project/cloud_writes_pve.go`). The image's disk was rounded up and the server's down.
- **A create that waits in the queue is tried again when Proxmox does not answer for a pinned image**
  (`internal/platform/project/cloud_server_job_pve.go`), and does not end with "Image is no longer available".
