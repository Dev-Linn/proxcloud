## 2026-12-22: PR #1125 Installer gateway MAC announcements over optional SSH

**What changed**
- Stage 60 and `add-node` can use the installer inventory's SSH credentials and root privileges on Proxmox nodes to
  persist and verify the gateway MAC workaround. Unverified nodes get manual instructions; the installer continues.

**Why**
- `simple` SDN bridges can change MAC when a guest port leaves. The gateway announcement needs a node-local setting
  that the portal's Proxmox API credential cannot set.

**Diagrams updated:** `c2-containers.md` (C2c and the component table).

**Files:** `installer/playbooks/gateway-arp.yml`, `installer/playbooks/60-register.yml`,
`installer/playbooks/70-add-node.yml`, `docs/architecture/c4/c2-containers.md`.
