### Fixed

- **The held-VMID check reads the answer of pve-manager 9.2.30 and later.** `GET /cluster/nextid?vmid=<id>` answers a
  held id with 400 `vmid: guest ID <id> is already in use` from pve-manager 9.2.30 (it said `VM <id> already exists`
  before). `VMIDFree` knew only the old wording and returned an error, so every check that asks whether a VM id is
  still held failed: a managed platform install stopped at its images stage with `image_import_failed` (seen on a
  three-node lab on pve-manager 9.3.1), and the server inventory could not retire a row. Both wordings now mean
  "held"; any other answer is still an error, never "free" (`internal/cloud/pve/cluster.go`).
