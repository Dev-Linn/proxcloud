### Fixed

- **A Kubernetes cluster on a network in a `simple` zone stays on one Proxmox node** (#1215). Such a zone does not connect
  Proxmox nodes. Workers were spread over all nodes with the image, so on a site with several nodes pods and DNS failed
  between them while the cluster read `READY`. A create now takes one node on which all node groups fit, a group that
  autoscales at its maximum, and more workers, a new group or a higher maximum go to that node. When there is no room the
  answer is 409 with the reason, and 503 while the zone cannot be read. A cluster that is spread over several nodes already
  gets no more workers (409): create a new one, or lower its node groups to one node. Other changes to it work as before.
  Nothing changes on a plain bridge, in a VLAN, EVPN, QinQ or VXLAN zone, or on a site with one node
  (`internal/platform/project/cloud_kamaji_placement.go`).
