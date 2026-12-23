### Fixed

- **Several servers created at once no longer end in `ERROR`** (#1135). Proxmox hands out the next free VM id until the first clone has written its
  config, so two creates in the same second could get one id. The second server showed "The server is busy with another operation. Try again in
  a moment". The portal's creates (servers, rebuilds, images, imports and the holders of volumes) now take their id in turn, also across API replicas. A VM that another program makes in Proxmox at
  that moment can still take the id.
