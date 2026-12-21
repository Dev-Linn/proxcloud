package pve

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// platformTokensPVE is the mintPVE model (a Proxmox that filters GET /access/acl and PUT /access/acl by
// Permissions.Modify, as PVE does) with the two status overrides the error cases need: a list or a delete answered
// with another status (403: a portal token without User.Modify on the group; 500: a failure). A token's comment is
// the mark EnrollScript puts on it.
func platformTokensPVE(t *testing.T, tokens map[string]string, listStatus, delStatus map[string]int) (*mintPVE, *Client) {
	const id = "pi-0a1b2c3d"
	f := newMintPVE()
	f.comments = map[string]string{}
	for token, comment := range tokens {
		f.tokens = append(f.tokens, token)
		f.comments[token] = comment
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method == http.MethodGet && len(path) > len("/api2/json/access/users/") && path[len(path)-6:] == "/token" {
			user := path[len("/api2/json/access/users/") : len(path)-6]
			if st := listStatus[user]; st != 0 {
				w.WriteHeader(st)
				fmt.Fprint(w, `{"data":null,"message":"Permission check failed"}`)
				return
			}
		}
		if r.Method == http.MethodDelete {
			const p = "/api2/json/access/users/"
			if len(path) > len(p) && path[:len(p)] == p {
				for token, st := range delStatus {
					user, name, _ := cutToken(token)
					if path == p+user+"/token/"+name {
						w.WriteHeader(st)
						fmt.Fprint(w, `{"data":null,"message":"Permission check failed"}`)
						return
					}
				}
			}
		}
		f.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{APIURL: srv.URL, TokenID: DefaultPlatformTokenID, Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func cutToken(token string) (user, name string, ok bool) {
	for i := 0; i < len(token); i++ {
		if token[i] == '!' {
			return token[:i], token[i+1:], true
		}
	}
	return "", "", false
}

// The rows of the two platform tokens the portal token may not modify (ManagedACLs): on "/", /pool/proxcloud-system
// and /pool/proxcloud-seed for capmox@pve!capi, and /pool/proxcloud-system for csi@pve!csi. GET /access/acl does not
// list them to the portal token, so DeleteAPIToken leaves them in user.cfg as dead lines until Proxmox next writes
// that file (the warning "ignore invalid acl token" at every pveum/pvesh call meanwhile, as docs/proxmox-permissions.md
// describes); they are harmless and the next install's root command clears them.
var platformTokenInvisibleRows = []ACLEntry{
	{Path: "/", RoleID: roleCAPI, Type: "token", UGID: CAPITokenID},
	{Path: "/pool/" + SystemPool, RoleID: roleCAPI, Type: "token", UGID: CAPITokenID, Propagate: 1},
	{Path: "/pool/" + SeedPool, RoleID: roleCAPI, Type: "token", UGID: CAPITokenID, Propagate: 1},
	{Path: "/pool/" + SystemPool, RoleID: roleCSI, Type: "token", UGID: CSITokenID, Propagate: 1},
}

// RevokePlatformTokens deletes a platform token only when its comment is this installation's mark; another comment
// (or none) is left and a token already gone gets no DELETE. Each delete runs DeleteAPIToken, which removes the
// token's ACL rows the portal token can see and modify — everything but the rows on "/", /pool/proxcloud-system and
// /pool/proxcloud-seed; those stay as dead lines, as in Proxmox. A 403 on the list or the delete (a portal token
// without User.Modify on the group) is "not checked" and no error; any other failure is an error and the other token
// is still handled.
func TestRevokePlatformTokens(t *testing.T) {
	const id = "pi-0a1b2c3d"
	mark := PlatformTokenMarker(id)
	for name, tt := range map[string]struct {
		tokens      map[string]string // "user!name" → comment
		listStatus  map[string]int    // user → status of the list
		delStatus   map[string]int    // "user!name" → status of the delete
		wantStates  map[string]string // tokenid → State
		wantDeletes []string
		wantErr     bool
	}{
		"both minted by this installation": {
			tokens:      map[string]string{CAPITokenID: mark, CSITokenID: mark},
			wantStates:  map[string]string{CAPITokenID: PlatformTokenDeleted, CSITokenID: PlatformTokenDeleted},
			wantDeletes: []string{CAPITokenID, CSITokenID},
		},
		"foreign and absent": {
			tokens:     map[string]string{CAPITokenID: "cluster-api of an older setup", "csi@pve!gateway": mark},
			wantStates: map[string]string{CAPITokenID: PlatformTokenLeft, CSITokenID: PlatformTokenGone},
		},
		"no comment at all is foreign": {
			tokens:     map[string]string{CAPITokenID: ""},
			wantStates: map[string]string{CAPITokenID: PlatformTokenLeft, CSITokenID: PlatformTokenGone},
		},
		"another installation's mark is foreign": {
			tokens:     map[string]string{CAPITokenID: PlatformTokenMarker("pi-ffffffff")},
			wantStates: map[string]string{CAPITokenID: PlatformTokenLeft, CSITokenID: PlatformTokenGone},
		},
		"list refused: not checked, nothing sent, no error": {
			tokens:     map[string]string{CAPITokenID: mark},
			listStatus: map[string]int{"capmox@pve": http.StatusForbidden, "csi@pve": http.StatusForbidden},
			wantStates: map[string]string{CAPITokenID: PlatformTokenNotChecked, CSITokenID: PlatformTokenNotChecked},
		},
		"delete refused: not checked, the other token still deleted": {
			tokens:      map[string]string{CAPITokenID: mark, CSITokenID: mark},
			delStatus:   map[string]int{CAPITokenID: http.StatusForbidden},
			wantStates:  map[string]string{CAPITokenID: PlatformTokenNotChecked, CSITokenID: PlatformTokenDeleted},
			wantDeletes: []string{CSITokenID},
		},
		"list fails: error, the other token still deleted": {
			tokens:      map[string]string{CSITokenID: mark},
			listStatus:  map[string]int{"capmox@pve": http.StatusInternalServerError},
			wantStates:  map[string]string{CSITokenID: PlatformTokenDeleted},
			wantDeletes: []string{CSITokenID},
			wantErr:     true,
		},
		"delete fails: error, no result for it": {
			tokens:      map[string]string{CAPITokenID: mark, CSITokenID: mark},
			delStatus:   map[string]int{CAPITokenID: http.StatusInternalServerError},
			wantStates:  map[string]string{CSITokenID: PlatformTokenDeleted},
			wantDeletes: []string{CSITokenID},
			wantErr:     true,
		},
		"a second remove after both are gone sends no delete": {
			wantStates: map[string]string{CAPITokenID: PlatformTokenGone, CSITokenID: PlatformTokenGone},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := platformTokensPVE(t, tt.tokens, tt.listStatus, tt.delStatus)
			res, err := c.RevokePlatformTokens(context.Background(), id)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if got := slices.Clone(f.gone); !slices.Equal(got, tt.wantDeletes) {
				t.Errorf("DELETE sent for %v, want %v", got, tt.wantDeletes)
			}
			if len(res) != len(tt.wantStates) {
				t.Fatalf("results %+v, want %d", res, len(tt.wantStates))
			}
			for _, r := range res {
				if tt.wantStates[r.TokenID] != r.State {
					t.Errorf("%s: state %q, want %q (%+v)", r.TokenID, r.State, tt.wantStates[r.TokenID], r)
				}
			}
			// A deleted token keeps only the rows the portal token cannot modify (GET /access/acl does not list them to
			// it); everything else of it went before the delete. A token left (foreign) keeps all its rows.
			for _, a := range f.acl {
				if a.Type != "token" || (a.UGID != CAPITokenID && a.UGID != CSITokenID) {
					continue
				}
				deleted := slices.Contains(f.gone, a.UGID)
				if deleted && !slices.Contains(platformTokenInvisibleRows, a) {
					t.Errorf("row %+v of a deleted platform token was not removed", a)
				}
			}
			for _, dead := range f.dead() {
				if !slices.ContainsFunc(platformTokenInvisibleRows, func(w ACLEntry) bool { return w.Path == dead.Path && w.UGID == dead.UGID }) {
					t.Errorf("a dead row of a deleted token that the portal token could modify: %+v", dead)
				}
			}
			// A foreign token is left alone: neither deleted nor rid of its rows.
			for token, comment := range tt.tokens {
				if comment != mark {
					if !slices.Contains(f.tokens, token) {
						t.Errorf("a foreign token was deleted: %s", token)
					}
					if dead := f.dead(); slices.ContainsFunc(dead, func(a ACLEntry) bool { return a.UGID == token }) {
						t.Errorf("a foreign token read as deleted: %+v", dead)
					}
				}
			}
		})
	}
}

// The rows of the deleted platform tokens that the portal token may modify (its mint grant: /pool with Pool.Allocate,
// /nodes, /sdn/zones, the boot and ISO stores) are removed before the delete: none of them stays as a dead line. The
// rows of "/", /pool/proxcloud-system and /pool/proxcloud-seed, which the portal token may not modify, stay in
// user.cfg as dead lines until Proxmox next writes that file (the delete of a later token here, the next install's
// root command on a site), and are harmless meanwhile.
func TestRevokePlatformTokensRemovesTheRowsThePortalTokenMayModify(t *testing.T) {
	const id = "pi-0a1b2c3d"
	mark := PlatformTokenMarker(id)
	f, c := platformTokensPVE(t, map[string]string{CAPITokenID: mark, CSITokenID: mark}, nil, nil)
	// A row of another token is not touched, and a foreign token of one of the fixed ids is not deleted.
	f.acl = append(f.acl, ACLEntry{Path: "/pool/pc-p1", RoleID: roleCAPI, Type: "token", UGID: "capmox@pve!pc-x", Propagate: 1})
	if res, err := c.RevokePlatformTokens(context.Background(), id); err != nil || len(res) != 2 || res[0].State != PlatformTokenDeleted || res[1].State != PlatformTokenDeleted {
		t.Fatalf("RevokePlatformTokens: %+v, %v", res, err)
	}
	if !slices.ContainsFunc(f.acl, func(a ACLEntry) bool { return a.UGID == "capmox@pve!pc-x" && a.Path == "/pool/pc-p1" }) {
		t.Errorf("a foreign token's row was removed: %+v", f.acl)
	}
	// Every row of the two deleted tokens that is not one of the four the portal token cannot modify is gone; those
	// four are the only rows a dead line can be (the second delete's write of user.cfg dropped the first's).
	invisible := func(a ACLEntry) bool {
		return slices.ContainsFunc(platformTokenInvisibleRows, func(w ACLEntry) bool {
			return a.Path == w.Path && a.UGID == w.UGID && a.RoleID == w.RoleID
		})
	}
	for _, a := range f.acl {
		if (a.UGID == CAPITokenID || a.UGID == CSITokenID) && !invisible(a) {
			t.Errorf("row %+v of a deleted platform token was not removed", a)
		}
	}
	if dead := f.dead(); len(dead) == 0 || len(dead) > len(platformTokenInvisibleRows) {
		t.Fatalf("dead rows %+v, want at most the %d the portal token cannot modify", dead, len(platformTokenInvisibleRows))
	}
	for _, dead := range f.dead() {
		if !invisible(dead) {
			t.Errorf("a dead row the portal token could modify: %+v", dead)
		}
	}
	// A second Remove (both tokens gone) sends no delete and no ACL write.
	writes := len(f.gone)
	if res, err := c.RevokePlatformTokens(context.Background(), id); err != nil || res[0].State != PlatformTokenGone || res[1].State != PlatformTokenGone || len(f.gone) != writes {
		t.Errorf("second remove: %+v, %v, deletes %v", res, err, f.gone)
	}
}
