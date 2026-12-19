## 2026-12-19: Root SSH login for a server created with username root

**What changed**
- Tenant VMs: a server created with password login user `root` now accepts root's password over SSH (an sshd drop-in
  `PermitRootLogin yes`, written and reloaded by a platform vendor-data script part, plus `disable_root: false`). The
  create form warns about the brute-force exposure. No new component, route or credential store.

**Why**
- OpenSSH's `PermitRootLogin prohibit-password` default and cloud-init's `disable_root` forced command refused a create
  that reported success (#969). The owner chose to allow root login with a clear warning.

**Diagrams updated:** none (no container, component or relation changed).
