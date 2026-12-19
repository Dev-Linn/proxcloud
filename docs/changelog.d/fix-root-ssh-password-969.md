### Fixed

- **A server created with password login user `root` logs in over SSH with that password** (#969). (A login user is
  only sent with a password; there is no key-only create with a login user.) OpenSSH on every published image
  defaults to `PermitRootLogin prohibit-password`, so a password set on `root` was refused. When the login user is
  `root`, the seed sets `disable_root: false` and delivers `/etc/ssh/sshd_config.d/00-proxcloud-root-login.conf`
  (`PermitRootLogin yes`) and an sshd reload as a vendor-data script part, not `write_files`/`runcmd`, so a tenant's
  own `userData` lists no longer drop it (`internal/cloud/pve/seed.go`). The `users` entry stays in the vendor-data
  cloud-config; a tenant `users` list still wins, as for every login user. Root password login over SSH is exposed to
  brute force: the create form warns when the username is `root` and recommends a normal user (with `sudo`)
  (`web/client/src/pages/servers/CreateServerPage.tsx`, `docs/api.md`, `docs/cloud-integration.md`). The form hint
  no longer suggests `root` as the default account.
