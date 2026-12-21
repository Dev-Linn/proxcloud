### Fixed

- **Platform Remove deletes the two platform tokens it minted, so a new install enrolls again** (#1041). Remove kept
  `capmox@pve!capi` and `csi@pve!csi` under the old installation's comment `proxcloud:<old id>`; the next install's
  root command of step 2 stops on a token of that fixed id it did not mark and whose secret the portal does not
  hold, so it needed a manual `pveum user token remove` first. Remove now deletes each token **when its comment is
  this installation's** (`pve.RevokePlatformTokens` in `internal/cloud/pve/access.go`, called from
  `internal/platformlife/platformtokens.go` in `remove-seed`), with the ACL rows the portal token may modify (the rows on
  `/`, `/pool/proxcloud-system` and `/pool/proxcloud-seed` are not listed to it and stay as harmless `user.cfg` lines
  until its next write, which the next install's root command makes); a token of that name with
  another comment is left in place and the stage's item (`token-capi`, `token-csi`) names the `pveum` command; a
  token already gone sends no delete (`gone`); a portal token that may not list them (no `User.Modify` on
  `/access/groups/proxcloud-kube`) notes them `not checked` and does not fail the Remove; any other failure is
  `platform_token_delete_failed`. The removed card no longer prints the two `pveum user token remove` commands and keeps the finished
  removal's run card, whose items name what was left (`web/admin/src/pages/platform/PlatformPage.tsx`); docs: `docs/managed-services.md`, `docs/proxmox-permissions.md`,
  `docs/api.md`. The installer path (`mode: split`) mints its tokens in stage 10 with another comment and is
  untouched.
