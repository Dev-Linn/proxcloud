### Fixed

- **The installer mitigates gateway MAC changes on `simple` Proxmox sites** (#1125,
  `installer/playbooks/gateway-arp.yml`, `installer/playbooks/60-register.yml`, `installer/playbooks/70-add-node.yml`,
  `installer/inventory/example/hosts.yml`, `installer/tests/test_registration.py`,
  `installer/tests/test_sandbox_mirror.py`, `installer/tests/test_services_argocd.py`, `docs/cloud-integration.md`,
  `docs/install.md`, `docs/onboarding.md`,
  `docs/quickstart.md`, `docs/architecture/c4/c2-containers.md`). Stopping one server can interrupt the other servers'
  outbound traffic for about 45 seconds. Install, upgrade and `make add-node` try to persist and verify
  `net.ipv4.conf.all.arp_notify=1` on applicable Proxmox nodes the installer can reach with root privileges. They print
  manual commands for each unverified node and continue. Proxmox SSH access is optional for the workaround.
