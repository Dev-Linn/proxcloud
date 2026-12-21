## 2026-12-21: Platform Remove deletes the platform tokens it minted

**What changed**
- `internal/platformlife` Remove (`platformtokens.go`, stages `remove-seed` of both paths) deletes the two platform
  tokens `capmox@pve!capi` and `csi@pve!csi` when each carries this installation's comment mark
  `proxcloud:<installation id>` that the root command of step 2 (pve.EnrollScript) puts on the tokens it makes, with
  the ACL rows the portal token may modify (`pve.RevokePlatformTokens` on the portal token's `User.Modify` on
  `/access/groups/proxcloud-kube`; the rows on `/`, `/pool/proxcloud-system` and `/pool/proxcloud-seed` are not listed
  to it and stay as harmless `user.cfg` lines until its next write).
  A token of that fixed id with another comment (or none) is left in place; a token already gone sends no delete; a
  portal token that may not list them (no `User.Modify` on `/access/groups/proxcloud-kube`) notes them `not checked`
  and does not fail the Remove; any other failure ends `remove-seed` with `platform_token_delete_failed`. Items
  `token-capi` and `token-csi` on the `remove-seed` stage. No new component, route or credential; no new Proxmox right (the portal
  token already holds that grant to mint tenant cluster tokens).

**Why**
- A Remove left the tokens behind, so a new install on the same Proxmox cluster could not enroll: its root command
  stopped on both tokens, which carry the old installation's comment and whose secret the portal does not hold
  (#1041). Deleting exactly the tokens carrying this installation's comment keeps a foreign token of that fixed id
  untouched.

**Diagrams updated:** none (no container, component or relation changed; c3-components.md "Platform runs" row text
updated).
