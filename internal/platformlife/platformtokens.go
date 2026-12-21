package platformlife

// platformtokens.go — the two platform tokens of a platform (capmox@pve!capi and csi@pve!csi, minted by the root
// command of step 2, pve.EnrollScript) at Remove. The command marks them with the comment pve.PlatformTokenMarker(id);
// Remove deletes exactly the tokens carrying it, so a new install on the same Proxmox cluster can enroll again: its
// root command stops on a token of that id whose comment is not its own and whose secret the portal does not hold.
// A token with another comment may be in use by something else and is left in place.

import (
	"context"
	"fmt"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// removePlatformTokens deletes the two platform tokens when they carry this installation's comment mark and answers
// the items a Remove shows, one per token: token-capi and token-csi. A token already gone is state "gone" and sends no
// delete, so a Remove started again after a crash reads the same. The portal token does the work (User.Modify on the
// group of the two users, pve.KubeMintGroup); a portal token without it leaves the token "not checked", named with the
// command to run as root. On an error what was done so far is noted on the stage before the error is returned.
func (x *acq) removePlatformTokens(ctx context.Context) ([]StageItem, error) {
	res, err := x.portal.RevokePlatformTokens(ctx, x.in.ID)
	var items []StageItem
	marker := pve.PlatformTokenMarker(x.in.ID)
	for _, r := range res {
		user, _, _ := strings.Cut(r.TokenID, "!")
		it := StageItem{ID: "token-" + r.Name}
		switch r.State {
		case pve.PlatformTokenDeleted:
			it.State, it.Message = "deleted", fmt.Sprintf("The token %s carries the comment %s of this installation: it was deleted. Its ACL rows on the paths the portal token may modify were removed first; rows on /, /pool/%s or /pool/%s, which the portal token may not modify, stay in Proxmox's user.cfg until its next write, which the next install's root command makes.", r.TokenID, marker, pve.SystemPool, pve.SeedPool)
		case pve.PlatformTokenGone:
			it.State, it.Message = "gone", fmt.Sprintf("Proxmox has no token %s.", r.TokenID)
		case pve.PlatformTokenLeft:
			comment := r.Comment
			if comment == "" {
				comment = "none"
			}
			it.State, it.Message = "left", fmt.Sprintf("The token %s exists with another comment (%s): it was not made for this installation, so it was left in place. "+
				"If nothing uses it, remove it as root on one node: pveum user token remove %s %s", r.TokenID, comment, user, r.Name)
		case pve.PlatformTokenNotChecked:
			it.State, it.Message = "not checked", fmt.Sprintf("The portal token may not list or delete the tokens of %s (User.Modify on /access/groups/%s: the Check's privileges:kubemint row names what to run, and mint-scope names a user outside the group): "+
				"the token %s was not checked. When it carries the comment %s, remove it as root on one node: pveum user token remove %s %s",
				user, pve.KubeMintGroup, r.TokenID, marker, user, r.Name)
		default:
			continue
		}
		items = append(items, it)
	}
	if err != nil {
		if len(items) > 0 {
			_ = x.note(ctx, items...)
		}
		return nil, classify(CodePlatformTokenDeleteFailed, fmt.Errorf("the platform tokens: %w", err))
	}
	return items, nil
}
