package platformlife

import (
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// Remove deletes the two platform tokens the root command of step 2 made for this installation — the ones carrying
// the comment mark proxcloud:<installation id> — after the seed is gone, and notes them in the stage's items. A new
// install can then enroll with the same root command. A token with another comment (or none) is
// left where it is, nothing is sent for it, and the item names the pveum command; a token already gone gets no DELETE
// and is noted "gone", so a Remove started again sends nothing.
func TestRemoveDeletesThePlatformTokensItMinted(t *testing.T) {
	mark := pve.PlatformTokenMarker(inID)
	asMinted := func(p *platform) {
		p.pve.tokens = []string{pve.CAPITokenID, pve.CSITokenID}
		p.pve.tokenComments = map[string]string{pve.CAPITokenID: mark, pve.CSITokenID: mark}
	}
	p := removal(t)
	asMinted(p)
	p.only(StageRemoveSeed)
	if end := p.until(8); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(StageRemoveSeed))
	}
	if len(p.pve.tokens) != 0 {
		t.Fatalf("tokens left on Proxmox: %v", p.pve.tokens)
	}
	s := p.stage(StageRemoveSeed)
	for _, id := range []string{"token-capi", "token-csi"} {
		it := item(s, id)
		if it == nil || it.State != "deleted" || !strings.Contains(it.Message, mark) {
			t.Fatalf("%s: item %+v, want state deleted with the mark in the message: %+v", id, it, s.Items)
		}
	}
	// Both deletes went after the seed VM's (the CAPI token deletes the seed and its CD), with the portal token (the
	// run's client: the fake records the token id of every write).
	seedAt := slices.Index(p.pve.writes, "DELETE /nodes/pve1/qemu/120")
	capAt := slices.Index(p.pve.writes, "DELETE /access/users/capmox@pve/token/capi")
	csiAt := slices.Index(p.pve.writes, "DELETE /access/users/csi@pve/token/csi")
	if seedAt < 0 || capAt < seedAt || csiAt < seedAt {
		t.Fatalf("the token deletes must come after the seed VM's delete: %v", p.pve.writes)
	}
	if p.pve.writers[capAt] != "proxcloud@pve!platform" || p.pve.writers[csiAt] != "proxcloud@pve!platform" {
		t.Fatalf("token deletes came with %s and %s, want the portal token", p.pve.writers[capAt], p.pve.writers[csiAt])
	}
	if len(p.pve.failed) != 0 {
		t.Fatalf("Proxmox answered with a 500: %v", p.pve.failed)
	}

	// Idempotent: a Remove started again after it finished sends no delete and notes both gone.
	p.again(StageRemoveSeed)
	writes := len(p.pve.writes)
	if end := p.until(5); end != "complete" {
		t.Fatalf("second Remove: end %s: %+v", end, p.stage(StageRemoveSeed))
	}
	if len(p.pve.writes) != writes {
		t.Fatalf("a second Remove wrote: %v", p.pve.writes[writes:])
	}
	s = p.stage(StageRemoveSeed)
	for _, id := range []string{"token-capi", "token-csi"} {
		if it := item(s, id); it == nil || it.State != "gone" {
			t.Fatalf("after it finished, %s: %+v", id, it)
		}
	}
}

// A foreign token (another comment, or none at all) is never deleted: it may be in use by something else. The
// stage says so, with the command an operator runs after checking.
func TestRemoveLeavesForeignPlatformTokens(t *testing.T) {
	for name, comments := range map[string]map[string]string{
		"another comment": {pve.CSITokenID: "cluster-api of an older setup"},
		"no comment":      {},
		"another site":    {pve.CSITokenID: pve.PlatformTokenMarker("pi-ffffffff")},
	} {
		t.Run(name, func(t *testing.T) {
			p := removal(t)
			p.pve.tokens = []string{pve.CSITokenID}
			p.pve.tokenComments = comments
			p.only(StageRemoveSeed)
			if end := p.until(8); end != "complete" {
				t.Fatalf("end %s: %+v", end, p.stage(StageRemoveSeed))
			}
			if !slices.Equal(p.pve.tokens, []string{pve.CSITokenID}) {
				t.Fatalf("a foreign token was deleted: %v", p.pve.tokens)
			}
			for _, w := range p.pve.writes {
				if strings.HasPrefix(w, "DELETE ") && strings.Contains(w, "/access/users/csi@pve/") && w != "DELETE /access/users/csi@pve/token/csi" {
					// (a bare delete of the token cannot happen through DeleteAPIToken's /token/<name> path; any
					// DELETE naming the token is a bug)
					t.Fatalf("a delete for a foreign token: %v", p.pve.writes)
				}
				if w == "DELETE /access/users/csi@pve/token/csi" {
					t.Fatalf("a delete was sent for the foreign token: %v", p.pve.writes)
				}
			}
			s := p.stage(StageRemoveSeed)
			it := item(s, "token-csi")
			if it == nil || it.State != "left" || !strings.Contains(it.Message, "pveum user token remove csi@pve csi") {
				t.Fatalf("item %+v: %+v", it, s.Items)
			}
			// The CAPI token was absent: gone, no delete.
			if capi := item(s, "token-capi"); capi == nil || capi.State != "gone" {
				t.Fatalf("token-capi item %+v", capi)
			}
		})
	}
}

// A portal token that may not list the platform tokens (no User.Modify on /access/groups/proxcloud-kube) does not
// fail the Remove: both are noted "not checked", with the command to run as root, and nothing is deleted.
func TestRemoveReportsTokensItMayNotRead(t *testing.T) {
	p := removal(t)
	p.pve.tokens = []string{pve.CAPITokenID, pve.CSITokenID}
	p.pve.tokenComments = map[string]string{pve.CAPITokenID: pve.PlatformTokenMarker(inID), pve.CSITokenID: pve.PlatformTokenMarker(inID)}
	p.pve.refuseTokenList = map[string]bool{"capmox@pve": true, "csi@pve": true}
	p.only(StageRemoveSeed)
	if end := p.until(8); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(StageRemoveSeed))
	}
	if len(p.pve.tokens) != 2 {
		t.Fatalf("tokens changed: %v", p.pve.tokens)
	}
	for _, id := range []string{"token-capi", "token-csi"} {
		it := item(p.stage(StageRemoveSeed), id)
		if it == nil || it.State != "not checked" || !strings.Contains(it.Message, "pveum user token remove") {
			t.Fatalf("%s: %+v", id, it)
		}
	}
}

// A delete Proxmox refuses with 500 is retried: the stage fails with platform_token_delete_failed after the retries,
// what was deleted is noted, and a Remove started again deletes the one left.
func TestRemovePlatformTokenDeleteFailure(t *testing.T) {
	p := removal(t)
	p.pve.tokens = []string{pve.CAPITokenID, pve.CSITokenID}
	p.pve.tokenComments = map[string]string{pve.CAPITokenID: pve.PlatformTokenMarker(inID), pve.CSITokenID: pve.PlatformTokenMarker(inID)}
	// Every delete of capi answers 500 (failOnce is per request); 40 retries would take long: let it fail once and
	// prove the retry deletes it, then fail csi once to see the error path.
	p.pve.failOnce["DELETE /access/users/capmox@pve/token/capi"] = `{"errors":{"tokenid":"cannot write user.cfg"}}`
	p.only(StageRemoveSeed)
	if end := p.until(8); end != "complete" {
		t.Fatalf("a delete that failed once must be retried and succeed: end %s: %+v", end, p.stage(StageRemoveSeed))
	}
	p = removal(t)
	p.pve.tokens = []string{pve.CAPITokenID, pve.CSITokenID}
	p.pve.tokenComments = map[string]string{pve.CAPITokenID: pve.PlatformTokenMarker(inID), pve.CSITokenID: pve.PlatformTokenMarker(inID)}
	// Fail every delete of csi: the stage must end failed with the code, after capi was deleted.
	csiDel := "DELETE /access/users/csi@pve/token/csi"
	p.pve.deny = map[string]int{csiDel: 500}
	p.only(StageRemoveSeed)
	p.jobs = &fakeJobs{}
	p.r.Jobs = p.jobs
	if end := p.until(50); end != "fail:"+CodePlatformTokenDeleteFailed {
		t.Fatalf("end %s: %+v", end, p.stage(StageRemoveSeed))
	}
	if slices.Contains(p.pve.tokens, pve.CAPITokenID) {
		t.Fatalf("capi was not deleted before csi failed: %v", p.pve.tokens)
	}
	// The retry re-reads Proxmox: capi was deleted by the first attempt, so its item reads gone now; csi is the one
	// that failed and has no item.
	if it := item(p.stage(StageRemoveSeed), "token-capi"); it == nil || it.State != "gone" {
		t.Fatalf("token-capi item %+v: %+v", it, p.stage(StageRemoveSeed).Items)
	}
	// Remove again after the refusal clears: csi is deleted now, capi reads gone.
	delete(p.pve.deny, csiDel)
	p.again(StageRemoveSeed)
	if end := p.until(8); end != "complete" || len(p.pve.tokens) != 0 {
		t.Fatalf("Remove again: end %s, tokens %v", end, p.pve.tokens)
	}
	if capi, csi := item(p.stage(StageRemoveSeed), "token-capi"), item(p.stage(StageRemoveSeed), "token-csi"); capi == nil || capi.State != "gone" || csi == nil || csi.State != "deleted" {
		t.Fatalf("after Remove again: capi %+v, csi %+v", capi, csi)
	}
}
