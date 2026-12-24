### Upgrade notes

- **A server create that the upgrade cuts off can end in `ERROR` although its server was made.** The release before this one did not
  record which VM was its own, so the portal takes none. The message asks to look for a server of that name in the list
  first: the next sync lists it if it was made.

### Fixed

- **A server create or a rebuild that loses its VM id to another guest is made again under a new id** (#1135). Proxmox can
  accept a clone and fail its task because something else took the id first: a node of a Kubernetes cluster, or a VM made
  in Proxmox by hand. The server then ended in `ERROR`. Now it stays in `BUILD` and gets the next free id. A clone that
  fails for any other reason still ends the create. The API log has a warning for each attempt that is made again
  ([docs](docs/cloud-integration.md)).
- **A create that is resumed after a restart takes only its own server.** When two servers of one project had the same name
  and the same VM id was given to both, the resumed create could end with the other one's server. It now knows its VM by
  the SMBIOS UUID.
- **A create that fails, or that another API process took over, leaves the server that got its VM id alone.** It could destroy
  that server, write its own cloud-init seed to it, or give back that server's address, seed and outbound filter record. The
  same holds for a load balancer whose build fails.
- **Deleting a server or a load balancer keeps the address of the next server with its VM id.** Proxmox can give the id to
  a new server before the portal hears that the old one is gone.
- **No clone is made from a VM that took the place of a deleted image.** The image is checked right before each clone, also in a
  rebuild, which answers 409 "Image … is no longer available". A cluster that does not answer for a moment no longer reads
  as an image that is gone.
