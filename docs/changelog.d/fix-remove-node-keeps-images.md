### Upgrade notes

- Do not run `make remove-node` of an earlier version on a site with data: its first run deletes every template of the node,
  customers' private images too. The new one stops where the old one deleted, so a site with templates that the installer
  built now moves or deletes them by hand first ([how](docs/install.md#remove-a-node)).

### Fixed

- **`make remove-node` no longer deletes customers' images** (`installer/playbooks/71-remove-node.yml`). Its first run
  deleted every template of the node, before it asked whether the node is off: private images, and the only copy of an OS
  image on shared storage. It now deletes no template. It stops with a list of the servers, containers and templates that
  it cannot prove to be on another node too, and says what to do with them. Only when Proxmox reports the node as offline
  does it take the entries of proven copies out of Proxmox and remove the member; `unknown` does not count as off.
- **`make remove-node` works for a dead node.** It asked the dead node to delete its templates, or took them for running
  servers, and could not finish.
