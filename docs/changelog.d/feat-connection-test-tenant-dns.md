### Added

- **The connection test warns when customer servers would get a DNS server they may not reach** (#1260). On a network
  without DHCP a server and a load balancer are given the DNS servers of their Proxmox node, unless they or their OS
  template set others in Proxmox. When one of the node's is in a management network of the nodes, `blockedCidrs`,
  `sandboxCidrs` or `cidrPool`, tenant networks may not reach it: names do not resolve, and a load balancer can stay in
  `BUILD`. A loopback address such as `127.0.0.1` is no use to them either. The new row `tenant-dns` of `?checks=all`
  names the DNS server, the node and the network. It is an item of the step **Network** in Platform setup, never fails
  and does not hold Go live back. It reads the nodes only, not the DNS servers set on a server or a template. No
  machine's DNS changes. What an operator can do today is in `docs/cloud-integration.md`, "DNS servers of customer servers"
  (`internal/platform/admin/pveadmin.go`, `internal/platform/admin/setupstatus.go`).
