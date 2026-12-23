package pve

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Access management: the narrow per-cluster tokens of managed Kubernetes, and their revocation.

// CreateUser creates a PVE-realm user (idempotent: "already exists" is not an error).
func (c *Client) CreateUser(ctx context.Context, userid, comment string) error {
	form := formVals{"userid": userid, "comment": comment}.values()
	err := c.post(ctx, "/access/users", form, nil)
	if err != nil {
		if ae, ok := err.(*APIError); ok && strings.Contains(strings.ToLower(ae.Error()), "already exists") {
			return nil
		}
	}
	return err
}

// CreateAPIToken mints a token for a user. Returns the full token id + secret —
// the secret is shown exactly once by PVE, so the caller must persist it.
// privsep=true keeps the token's rights bounded by its own ACLs, not the user's.
func (c *Client) CreateAPIToken(ctx context.Context, userid, tokenName string) (tokenID, secret string, err error) {
	form := formVals{"privsep": "1"}.values()
	var out struct {
		FullTokenID string `json:"full-tokenid"`
		Value       string `json:"value"`
	}
	path := "/access/users/" + url.PathEscape(userid) + "/token/" + url.PathEscape(tokenName)
	if err := c.post(ctx, path, form, &out); err != nil {
		return "", "", err
	}
	return out.FullTokenID, out.Value, nil
}

// DeleteAPIToken revokes a token. Absent token is not an error (idempotent revoke).
//
// The token's own ACL rows go first. PVE stops honouring a deleted token's rows at once, but leaves the lines in
// user.cfg until the file is written again, warns "ignore invalid acl token" at every pveum and pvesh call meanwhile,
// and no longer lists them, so they can only be removed while the token exists. Only rows whose ugid is exactly this
// token are touched. It needs no new privilege: each row is on a path the caller wrote it on when it minted the
// token, and the list shows the caller the rows it may modify. A row that cannot be read or removed does not hold
// the revocation: the token is deleted all the same, and nothing could remove the row afterwards anyway.
func (c *Client) DeleteAPIToken(ctx context.Context, userid, tokenName string) error {
	token := userid + "!" + tokenName
	if acls, err := c.ListACL(ctx); err == nil {
		for _, a := range acls {
			if a.Type == "token" && a.UGID == token {
				_ = c.SetACL(ctx, a.Path, a.RoleID, []string{token}, true)
			}
		}
	}
	path := "/access/users/" + url.PathEscape(userid) + "/token/" + url.PathEscape(tokenName)
	err := c.delete(ctx, path, nil, nil)
	if err != nil && (IsNotFound(err) || isTokenAbsent(err)) {
		return nil
	}
	return err
}

// isTokenAbsent: PVE answers a missing token or user with a 500 naming it, not a 404. Only that answer: "no such host" from
// the dialer or a 401 for our own token means the token may still be live, and a release that takes it for revoked
// never comes back to it.
func isTokenAbsent(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusInternalServerError {
		return false
	}
	msg := ae.Error()
	return strings.Contains(msg, "no such token") || strings.Contains(msg, "no such user")
}

// SetACL grants (or with del revokes) a role on a path for users/tokens.
// path e.g. "/pool/tp-abc123", roles e.g. "PVEVMAdmin".
func (c *Client) SetACL(ctx context.Context, path, roles string, tokens []string, del bool) error {
	form := formVals{
		"path":   path,
		"roles":  roles,
		"tokens": strings.Join(tokens, ","),
		"delete": pbool(del),
	}.values()
	return c.put(ctx, "/access/acl", form, nil)
}

// Users and roles the per-cluster tokens hang off (docs/proxmox-permissions.md).
const (
	capiUser       = "capmox@pve"
	csiUser        = "csi@pve"
	roleCAPI       = "ProxCloudCAPI"
	roleCSI        = "ProxCloudCSI"
	roleTemplate   = "PVETemplateUser"
	roleISOStorage = "PVEDatastoreAdmin"
)

// ClusterTokenScope is what one tenant cluster's tokens may touch.
type ClusterTokenScope struct {
	Pool, TemplatePool string
	BootStorage        string // where CAPMOX clones the workers' boot disks
	ISOStorage         string // where CAPMOX uploads the bootstrap ISO
	Zone, Vnet         string
}

// ClusterTokens are the tokens of one cluster. CAPMOX stays on the management side. No CSI token is minted: tenant
// block volumes go through the CSI gateway's own token. Clusters from before it may still hold csi@pve!<id>, which
// RevokeClusterTokens deletes too.
type ClusterTokens struct{ CAPIID, CAPISecret string }

// MintClusterTokens creates the tokens and their ACLs. Revoking is RevokeClusterTokens; a failure
// half way revokes what was made, so a refused create leaves nothing behind.
func (c *Client) MintClusterTokens(ctx context.Context, clusterID string, sc ClusterTokenScope) (t ClusterTokens, err error) {
	defer func() {
		if err != nil {
			_ = c.RevokeClusterTokens(context.WithoutCancel(ctx), clusterID)
		}
	}()
	if t.CAPIID, t.CAPISecret, err = c.CreateAPIToken(ctx, capiUser, clusterID); err != nil {
		return t, err
	}
	grants := []struct{ path, role, token string }{
		{"/pool/" + sc.Pool, roleCAPI, t.CAPIID},
		{"/storage/" + sc.BootStorage, roleCAPI, t.CAPIID},
		{"/pool/" + sc.TemplatePool, roleTemplate, t.CAPIID},
		{"/nodes", roleCAPI, t.CAPIID},
		// A clone is checked against the NICs of the template, and a node template sits on a node bridge.
		{"/sdn/zones/localnetwork", roleCAPI, t.CAPIID},
		{"/storage/" + sc.ISOStorage, roleISOStorage, t.CAPIID},
	}
	if sc.Zone != "" {
		grants = append(grants, struct{ path, role, token string }{"/sdn/zones/" + sc.Zone + "/" + sc.Vnet, roleCAPI, t.CAPIID})
	}
	for _, g := range grants {
		if err = c.SetACL(ctx, g.path, g.role, []string{g.token}, false); err != nil {
			return t, err
		}
	}
	return t, nil
}

// SandboxPool holds the sandbox machines of a managed platform (platformlife, spec.sandbox): the node group `sandbox` of
// the platform cluster (shared) or the workers of the platform's own cluster pc-sandbox (separate). A pool of its own
// and not SystemPool, where the portal token holds NoAccess: the provider sync writes the VM firewall of a sandbox VM
// with the portal token. The root script writes no row for it: the portal holds PlatformRole on it through /pool.
const SandboxPool = "proxcloud-sbx"

// SandboxPoolPrivileges is what the portal token must hold on SandboxPool to make the pool and to write the one row of
// SetSandboxPoolAccess (or a minted token's, MintClusterTokens): Pool.Allocate and every privilege of ProxCloudCAPI,
// which PVE takes in place of Permissions.Modify below /pool (docs/proxmox-permissions.md, "The mint grant in M1").
// It holds them through PlatformACLs' row on /pool unless a row of its own on the pool replaces that one.
func SandboxPoolPrivileges() PrivCheck {
	return PrivCheck{Path: "/pool/" + SandboxPool, Privs: slices.Concat([]string{"Pool.Allocate"}, ManagedRoles[0].Privs)}
}

// SetSandboxPoolAccess writes (or with del removes) the one ACL row that lets the platform's own CAPMOX build machines
// in SandboxPool: ProxCloudCAPI for the token CAPITokenID, on that pool alone. The user capmox@pve holds the role on
// /pool already (ManagedACLs); a privilege-separated token holds the intersection, so this row is what opens the pool.
//
// A write reads the rows first and sends nothing when the row is there: a run passes here at every look of its stage,
// and each PUT is a line in the node's log. A row deleted by hand is not listed, so it is written again. A list that
// fails, or that does not show the row (a token that may not modify the path sees no row of it), proves nothing: the
// write is sent.
func (c *Client) SetSandboxPoolAccess(ctx context.Context, del bool) error {
	path := "/pool/" + SandboxPool
	if acls, err := c.ListACL(ctx); err == nil && !del {
		for _, a := range acls {
			if a.Path == path && a.RoleID == roleCAPI && a.Type == "token" && a.UGID == CAPITokenID && a.Propagate == 1 {
				return nil
			}
		}
	}
	return c.SetACL(ctx, path, roleCAPI, []string{CAPITokenID}, del)
}

// RevokeClusterTokens deletes the tokens, each after its own ACL rows (DeleteAPIToken).
func (c *Client) RevokeClusterTokens(ctx context.Context, clusterID string) error {
	return errors.Join(c.DeleteAPIToken(ctx, capiUser, clusterID), c.RevokeClusterCSIToken(ctx, clusterID))
}

// RevokeStaleClusterTokens is RevokeClusterTokens for a caller that cannot know whether a token exists: a mint that
// first takes away what an earlier attempt may have left. It lists before each delete (revokeMinted), so a first mint
// sends no delete at all. A release of a cluster that has its token keeps RevokeClusterTokens and its one call.
func (c *Client) RevokeStaleClusterTokens(ctx context.Context, clusterID string) error {
	return errors.Join(c.revokeMinted(ctx, capiUser, clusterID), c.revokeMinted(ctx, csiUser, clusterID))
}

// RevokeClusterCSIToken deletes the cluster's csi@pve!<id> token alone: a cluster moved onto the CSI gateway keeps its
// CAPI token. A token already gone counts as revoked. No cluster made since the CSI gateway has one.
func (c *Client) RevokeClusterCSIToken(ctx context.Context, clusterID string) error {
	return c.revokeMinted(ctx, csiUser, clusterID)
}

// csiGatewayTokenName is the name of every gateway token the portal makes. The installer's is csi@pve!gateway, and an
// operator may have a csi@pve!gateway-prod: the portal never deletes a token with another name.
var csiGatewayTokenName = regexp.MustCompile(`^gateway-[0-9a-f]{8}$`)

// MintCSIGatewayToken creates a token for the CSI gateway under csi@pve, with no right of its own: GrantCSIGateway
// gives it its rows. The portal token may create it because csi@pve is a member of KubeMintGroup.
func (c *Client) MintCSIGatewayToken(ctx context.Context) (tokenID, secret string, err error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	return c.CreateAPIToken(ctx, csiUser, "gateway-"+hex.EncodeToString(b))
}

// DeleteCSIGatewayToken deletes a gateway token the portal made. deleted is false, and nothing is sent, for any other.
func (c *Client) DeleteCSIGatewayToken(ctx context.Context, tokenID string) (deleted bool, err error) {
	name, ok := strings.CutPrefix(tokenID, csiUser+"!")
	if !ok || !csiGatewayTokenName.MatchString(name) {
		return false, nil
	}
	return true, c.DeleteAPIToken(ctx, csiUser, name)
}

// CSIGatewayPrivileges is what the gateway's token must hold: on the pool of each project with a cluster what an
// attach and a detach need, on each store what a disk needs.
func CSIGatewayPrivileges(pools, stores []string) []PrivCheck {
	var out []PrivCheck
	for _, p := range pools {
		out = append(out, PrivCheck{Path: "/pool/" + p, Privs: []string{"VM.Audit", "VM.Config.Disk"}})
	}
	for _, s := range stores {
		out = append(out, PrivCheck{Path: "/storage/" + s, Privs: []string{"Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.Audit"}})
	}
	return out
}

// ErrGatewayRights: the gateway's token lacks rights although its row was written: another row, or the user's own
// rights, caps it on that path.
var ErrGatewayRights = errors.New("the CSI gateway's token lacks rights on Proxmox")

// GatewayLacks is what of checks the calling token does not hold: the paths with the missing privileges alone. One read
// (GET /access/permissions without a path) answers for every path that has an ACL row, so a site with hundreds of
// projects costs one call. A path it leaves out is asked for by itself only when a path above it is in the answer: a
// right is inherited from a row above, and that row's path is listed.
func (c *Client) GatewayLacks(ctx context.Context, checks []PrivCheck) ([]PrivCheck, error) {
	var all map[string]map[string]any // path → priv → propagate flag
	if err := c.get(ctx, "/access/permissions", nil, &all); err != nil {
		return nil, err
	}
	var out []PrivCheck
	for _, chk := range checks {
		have := map[string]bool{}
		for p := range all[chk.Path] {
			have[p] = true
		}
		for up := chk.Path; len(have) == 0 && up != "/"; {
			if up = path.Dir(up); len(all[up]) > 0 {
				var err error
				if have, err = c.Permissions(ctx, chk.Path); err != nil {
					return nil, err
				}
				break
			}
		}
		if miss := slices.DeleteFunc(slices.Clone(chk.Privs), func(p string) bool { return have[p] }); len(miss) > 0 {
			out = append(out, PrivCheck{Path: chk.Path, Privs: miss})
		}
	}
	return out, nil
}

// GrantCSIGateway makes sure tokenID holds CSIGatewayPrivileges. gw is a client on that token: it reads what the token
// holds, and only a path that lacks something gets a row, so a token with a wider grant of its own (the installer's, on
// /pool and /storage) is never touched. The role on a pool is ProxCloudCAPI: the portal token may write no role there
// that holds a privilege it lacks (Datastore.Allocate), and csi@pve caps it to its own rights.
// ponytail: one write per missing row, since Proxmox takes one path per call: a new token on a site with many hundreds
// of projects needs that many writes within the caller's time.
func (c *Client) GrantCSIGateway(ctx context.Context, gw *Client, tokenID string, pools, stores []string) error {
	lacks, err := gw.GatewayLacks(ctx, CSIGatewayPrivileges(pools, stores))
	if err != nil {
		return err
	}
	for _, chk := range lacks {
		role := roleCSI
		if strings.HasPrefix(chk.Path, "/pool/") {
			role = roleCAPI
		}
		if err := c.SetACL(ctx, chk.Path, role, []string{tokenID}, false); err != nil {
			return fmt.Errorf("write %s on %s: %w", role, chk.Path, err)
		}
	}
	for try := 1; len(lacks) > 0; try++ {
		if lacks, err = gw.GatewayLacks(ctx, lacks); err != nil {
			return err
		}
		if len(lacks) == 0 {
			break
		}
		if try == 3 {
			return fmt.Errorf("%w: %s lacks %s", ErrGatewayRights, tokenID, lacks[0])
		}
		// The node that answers may not have the new rows yet.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gatewayRightsWait):
		}
	}
	return nil
}

// gatewayRightsWait is the pause between two reads of the rows just written; the tests shorten it.
var gatewayRightsWait = time.Second

// UserToken is one token of a user, as GET /access/users/{user}/token lists it: tokenid is the name alone.
type UserToken struct {
	TokenID string `json:"tokenid"`
	Comment string `json:"comment"`
}

// ListUserTokens lists the tokens of a user. A user that does not exist has no token: the list is empty.
func (c *Client) ListUserTokens(ctx context.Context, user string) ([]UserToken, error) {
	var out []UserToken
	err := c.get(ctx, "/access/users/"+url.PathEscape(user)+"/token", nil, &out)
	if err != nil && isTokenAbsent(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// revokeMinted deletes the token user!name when it exists. PVE answers the delete of a token that was never made with
// a 500 in the node's log, so the user's tokens are listed first and nothing is sent when the list answers without
// it. A list that fails proves nothing: the delete is sent as before.
func (c *Client) revokeMinted(ctx context.Context, user, name string) error {
	if have, err := c.ListUserTokens(ctx, user); err == nil {
		if !slices.ContainsFunc(have, func(t UserToken) bool { return t.TokenID == name }) {
			return nil
		}
	}
	return c.DeleteAPIToken(ctx, user, name)
}

// PlatformTokenMarker returns the comment the root command of installationID (EnrollScript) puts on the two platform
// tokens it makes. Remove deletes exactly the tokens that carry it.
func PlatformTokenMarker(installationID string) string { return "proxcloud:" + installationID }

// PlatformTokenIDs are the two platform tokens of managed services, the fixed ids the root command of step 2 makes.
var PlatformTokenIDs = []string{CAPITokenID, CSITokenID}

// States of RevokePlatformTokens for one platform token.
const (
	// PlatformTokenDeleted: the token carried this installation's comment mark and was deleted. Its ACL rows on the paths
	// the portal token may modify went first; rows on the platform pools and on / stay as dead lines (see RevokePlatformTokens).
	PlatformTokenDeleted = "deleted"
	// PlatformTokenLeft: the token exists with another comment (or none); something else may use it, so it is untouched.
	PlatformTokenLeft = "left"
	// PlatformTokenNotChecked: the portal token may not list or delete it (403: it lacks User.Modify on the group).
	PlatformTokenNotChecked = "not checked"
	// PlatformTokenGone: the token does not exist.
	PlatformTokenGone = "gone"
)

// PlatformTokenResult is what RevokePlatformTokens found and did with one platform token.
type PlatformTokenResult struct {
	TokenID string // capmox@pve!capi or csi@pve!csi
	Name    string // capi or csi: the token name alone
	State   string // PlatformTokenDeleted, PlatformTokenLeft, PlatformTokenNotChecked or PlatformTokenGone
	Comment string // the comment Proxmox lists, when the token exists
}

// RevokePlatformTokens deletes the platform tokens capmox@pve!capi and csi@pve!csi when their comment is
// PlatformTokenMarker(installationID) — the mark the root command of step 2 (EnrollScript) puts on the tokens it makes
// — and never another token: one of that name with another comment (or none) may be in use by something else and is
// answered PlatformTokenLeft. A token already gone is PlatformTokenGone and sends no delete. The tokens are listed
// first because a delete alone cannot say whose token it is. Each delete also runs DeleteAPIToken, which removes the
// token's ACL rows on the paths the portal token may modify (GET /access/acl lists only those). The rows the portal
// token may not modify — capmox@pve!capi on "/", "/pool/proxcloud-system" and "/pool/proxcloud-seed", csi@pve!csi on
// "/pool/proxcloud-system" — are not listed to it and stay in user.cfg as dead lines until Proxmox next writes that
// file (the next install's root command does; Proxmox warns "ignore invalid acl token" meanwhile, and the lines are
// harmless, as DeleteAPIToken describes). The portal token may do this: it holds ProxCloudKubeToken (User.Modify) on
// the group of the two users (KubeMintGroup). A portal token that lacks it (no User.Modify on /access/groups/proxcloud-kube:
// the Check's privileges:kubemint and mint-scope rows name it) is answered PlatformTokenNotChecked for that token
// and nothing is sent: whose token it is cannot be known, and a Remove does not fail for lack of the right. It answers one result per token, in the order of PlatformTokenIDs,
// joined with any other error.
func (c *Client) RevokePlatformTokens(ctx context.Context, installationID string) ([]PlatformTokenResult, error) {
	marker := PlatformTokenMarker(installationID)
	var out []PlatformTokenResult
	var errs []error
	for _, id := range PlatformTokenIDs {
		user, name, _ := strings.Cut(id, "!")
		res := PlatformTokenResult{TokenID: id, Name: name}
		tokens, err := c.ListUserTokens(ctx, user)
		switch {
		case IsForbidden(err):
			res.State = PlatformTokenNotChecked
			out = append(out, res)
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("list the tokens of %s: %w", user, err))
			continue
		}
		i := slices.IndexFunc(tokens, func(t UserToken) bool { return t.TokenID == name })
		if i < 0 {
			res.State = PlatformTokenGone
			out = append(out, res)
			continue
		}
		res.Comment = tokens[i].Comment
		if res.Comment != marker {
			res.State = PlatformTokenLeft
			out = append(out, res)
			continue
		}
		err = c.DeleteAPIToken(ctx, user, name)
		switch {
		case IsForbidden(err):
			res.State = PlatformTokenNotChecked
		case err != nil:
			errs = append(errs, fmt.Errorf("delete the token %s: %w", id, err))
			continue
		default:
			res.State = PlatformTokenDeleted
		}
		out = append(out, res)
	}
	return out, errors.Join(errs...)
}

// PrivCheck is one ACL path and the privileges the token must hold there.
type PrivCheck struct {
	Path  string
	Privs []string
}

func (p PrivCheck) String() string { return strings.Join(p.Privs, ", ") + " on " + p.Path }

// PlatformPrivileges is the ProxCloudPlatform role as the portal token needs it,
// per ACL path (docs/proxmox-permissions.md keeps the pveum commands in sync).
// /pool stands in for every tenant pool: pools are created at runtime and
// inherit from it. Names verified against the PVE 9 pveum docs and API schema.
// Lab-verified (PVE 9.2): pool inheritance, and the NoAccess override on
// /pool/proxcloud-system (VM.Audit and VM.PowerMgmt are refused on a VM in it).
var PlatformPrivileges = []PrivCheck{
	// cluster status, PCI scan, datacenter firewall options and the cluster
	// security groups all check "/" itself (granted with propagate=0).
	{Path: "/", Privs: []string{"Sys.Audit", "Sys.Console", "Sys.Modify"}},
	// node firewall options (nftables preflight) and node network list
	// (management-bridge guard) check /nodes/{node}: PVEAuditor on /nodes.
	{Path: "/nodes", Privs: []string{"Sys.Audit"}},
	{Path: "/pool", Privs: []string{
		"Pool.Allocate", "Pool.Audit",
		"VM.Allocate", "VM.Audit", "VM.Clone",
		"VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk",
		"VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options",
		"VM.Backup", "VM.Console", "VM.GuestAgent.Audit", "VM.GuestAgent.Unrestricted", "VM.Migrate", "VM.PowerMgmt",
		"VM.Replicate", "VM.Snapshot", "VM.Snapshot.Rollback",
	}},
	{Path: "/sdn", Privs: []string{"SDN.Allocate", "SDN.Audit", "SDN.Use"}},
	// Read apart from /sdn: an ACL on /sdn/zones replaces what /sdn passes down, and zones and NICs check here.
	{Path: "/sdn/zones", Privs: []string{"SDN.Allocate", "SDN.Audit", "SDN.Use"}},
	{Path: "/storage", Privs: []string{"Datastore.AllocateSpace", "Datastore.AllocateTemplate", "Datastore.Audit"}},
	{Path: "/mapping/pci", Privs: []string{"Mapping.Audit", "Mapping.Use"}},
}

// The portal token's role and the pool it must not reach, as docs/proxmox-permissions.md names them.
const (
	PlatformRole = "ProxCloudPlatform"
	SystemPool   = "proxcloud-system"
)

// PlatformACL is one ACL of the portal token: Role on Path, granted to its user and to the token itself (a
// privilege-separated token holds the intersection of the two).
type PlatformACL struct {
	Path, Role string
	Propagate  bool
	GPUOnly    bool // only a cluster with GPUs needs it
}

// PlatformACLs are the ACLs that give the portal token PlatformPrivileges and nothing on the management VMs. It is
// what PlatformSetupScript writes; installer/playbooks/10-pve-identity.yml and docs/proxmox-permissions.md list the
// same rows.
var PlatformACLs = []PlatformACL{
	// Sys.* only, and not propagated: they must not reach /nodes.
	{Path: "/", Role: PlatformRole},
	{Path: "/nodes", Role: "PVEAuditor", Propagate: true},
	{Path: "/pool", Role: PlatformRole, Propagate: true},
	// The more specific path wins, and NoAccess cancels every other role.
	{Path: "/pool/" + SystemPool, Role: "NoAccess", Propagate: true},
	{Path: "/sdn", Role: PlatformRole, Propagate: true},
	{Path: "/storage", Role: PlatformRole, Propagate: true},
	{Path: "/mapping/pci", Role: PlatformRole, Propagate: true, GPUOnly: true},
}

// Managed services (docs/proxmox-permissions.md "Managed services"): the platform's own CAPMOX and proxmox-csi
// tokens, the pool of the seed VM, and the portal token's right to mint the per-cluster tokens of tenant clusters.
const (
	SeedPool     = "proxcloud-seed" // the seed VM alone; the portal and the CSI tokens get NoAccess there
	KubeMintRole = "ProxCloudKubeMint"
	// KubeTokenRole is User.Modify alone, granted on /access/groups/KubeMintGroup and nowhere else. PVE lets the
	// holder of User.Modify on /access/groups create a token for every user of the cluster, root@pam included
	// (PVE::RPCEnvironment, "userid-group"); on a group's path, for the members of that group only.
	KubeTokenRole = "ProxCloudKubeToken"
	KubeMintGroup = "proxcloud-kube"
	CAPITokenID   = capiUser + "!capi"
	CSITokenID    = csiUser + "!csi"
)

// vmConfig is stage 10's {{ vm_config }}.
var vmConfig = []string{"VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk", "VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options"}

// ManagedRole is a role of the managed-services identities and its privileges.
type ManagedRole struct {
	Name  string
	Privs []string
}

// ManagedRoles are the roles ManagedSetupScript creates, with the privileges installer stage 10 gives them.
var ManagedRoles = []ManagedRole{
	{roleCAPI, slices.Concat([]string{"Sys.Audit", "Pool.Audit", "VM.Allocate", "VM.Audit", "VM.Clone"}, vmConfig,
		[]string{"VM.GuestAgent.Audit", "VM.Migrate", "VM.PowerMgmt", "Datastore.AllocateSpace", "Datastore.Audit", "SDN.Use"})},
	{roleCSI, []string{"VM.Audit", "VM.Config.Disk", "Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.Audit"}},
	{KubeMintRole, []string{"Permissions.Modify"}},
	{KubeTokenRole, []string{"User.Modify"}},
}

// KubeMintGroupMembers are the users of KubeMintGroup, the only ones the portal token may create and delete tokens
// for: capmox@pve for the tenant clusters' tokens, csi@pve for the csi@pve!<id> tokens of clusters from before the CSI
// gateway, which a release or a move still deletes. Never the portal's own user, nor any user that is not the product's.
var KubeMintGroupMembers = []string{capiUser, csiUser}

// ManagedACL is one ACL row of the managed services, in stage 10's shape: Role on Path for User and for Token, ""
// for no row of that one. A privilege-separated token holds the intersection of its user's rights and its own.
type ManagedACL struct {
	Path, Role  string
	Propagate   bool
	User, Token string
}

// ManagedACLs are the rows ManagedSetupScript writes for the portal token portalTokenID, with boot the store of the
// platform VMs' disks (and of proxmox-csi's volumes), iso the node-local store of their bootstrap ISOs and importStorage
// PlatformSetupScript's (none when ""). Installer stage 10 writes the same rows in split_acls and nas_mint_acls,
// without the SeedPool ones and with two for the CSI gateway's token, which the script needs none for: the portal
// makes that token itself with the grants below (MintCSIGatewayToken, GrantCSIGateway). A test keeps the two equal.
func ManagedACLs(portalTokenID, boot, iso, importStorage string) []ManagedACL {
	portal, _, _ := strings.Cut(portalTokenID, "!")
	acls := []ManagedACL{
		// The platform's CAPMOX: the platform pools only. The user keeps /pool, /storage and /sdn/zones for the
		// tenant clusters' tokens the portal mints under it, and its own rows on the platform pools win over any
		// grant on /pool written for it later.
		{"/", roleCAPI, false, capiUser, CAPITokenID},
		{"/nodes", roleCAPI, true, capiUser, CAPITokenID},
		{"/pool", roleCAPI, true, capiUser, ""},
		{"/pool/" + SystemPool, roleCAPI, true, capiUser, CAPITokenID},
		{"/pool/" + SeedPool, roleCAPI, true, capiUser, CAPITokenID},
		{"/pool/" + TemplatePool, roleTemplate, true, capiUser, CAPITokenID},
		{"/sdn/zones", roleCAPI, true, capiUser, CAPITokenID},
		// CAPMOX puts each bootstrap ISO on the first iso store its token sees (bootiso.go): it sees boot and iso alone.
		{"/storage", roleCAPI, true, capiUser, ""},
		{"/storage/" + boot, roleCAPI, false, "", CAPITokenID},
		{"/storage/" + iso, roleISOStorage, false, capiUser, CAPITokenID},
		// The platform's proxmox-csi: disks of the workload VMs on boot. NoAccess on the user caps every csi@pve
		// token off the seed VM, the CSI gateway's included. Not off its disk on boot: Datastore.Allocate there
		// opens every volume on the store, whatever VM owns it (docs/proxmox-permissions.md).
		{"/pool", roleCSI, true, csiUser, ""},
		{"/pool/" + SystemPool, roleCSI, true, csiUser, CSITokenID},
		{"/pool/" + SeedPool, "NoAccess", true, csiUser, ""},
		{"/storage", roleCSI, true, csiUser, ""},
		{"/storage/" + boot, roleCSI, false, "", CSITokenID},
		// The portal mints and grants the tenant clusters' tokens: tokens for the members of KubeMintGroup alone
		// (never a row on /access/groups itself: KubeTokenRole), ACL writes on the paths below. An ACL on a path
		// replaces what its parent passes down, so /sdn/zones repeats the platform role. No row on /pool: on
		// /pool/<pool> PVE takes Pool.Allocate for a role whose privileges the caller holds there with propagate
		// (PVE::API2::ACL update_acl), and PlatformACLs gives the portal ProxCloudPlatform on /pool, which holds every
		// privilege of the two roles MintClusterTokens writes. Permissions.Modify there would let a stolen portal token
		// write any role on /pool itself, for any principal.
		{"/access/groups/" + KubeMintGroup, KubeTokenRole, false, portal, portalTokenID},
		{"/storage", KubeMintRole, true, portal, portalTokenID},
		{"/sdn/zones", KubeMintRole, true, portal, portalTokenID},
		{"/sdn/zones", PlatformRole, true, portal, portalTokenID},
		{"/nodes", KubeMintRole, false, portal, portalTokenID},
		{"/pool/" + SeedPool, "NoAccess", true, portal, portalTokenID},
	}
	if importStorage != "" {
		// The PVEDatastoreAdmin row there replaces what /storage passes down, and a tenant cluster's ISO or boot store
		// may be that store: without the mint role the portal could not write the cluster token's row on it. A row the
		// site wrote itself on another store does the same: the script reads the ACL for those (kubeMintShadowRows).
		acls = append(acls, ManagedACL{"/storage/" + importStorage, KubeMintRole, false, portal, portalTokenID})
	}
	return acls
}

// CAPIPrivileges is what CAPITokenID must hold, per ACL path, for the platform's CAPMOX and for the job that builds
// the seed (MissingPrivileges with a client on that token). boot and iso as for ManagedACLs.
func CAPIPrivileges(boot, iso string) []PrivCheck {
	return []PrivCheck{
		{Path: "/", Privs: []string{"Sys.Audit"}},
		{Path: "/nodes", Privs: []string{"Sys.Audit"}},
		{Path: "/pool/" + SystemPool, Privs: ManagedRoles[0].Privs},
		{Path: "/pool/" + SeedPool, Privs: ManagedRoles[0].Privs},
		{Path: "/pool/" + TemplatePool, Privs: []string{"VM.Audit", "VM.Clone"}},
		{Path: "/sdn/zones", Privs: []string{"SDN.Use"}},
		{Path: "/storage/" + boot, Privs: []string{"Datastore.AllocateSpace", "Datastore.Audit"}},
		{Path: "/storage/" + iso, Privs: bootISOPrivs},
	}
}

// CSIPrivileges is what CSITokenID must hold, per ACL path, for the platform's proxmox-csi on boot.
func CSIPrivileges(boot string) []PrivCheck {
	return []PrivCheck{
		{Path: "/pool/" + SystemPool, Privs: []string{"VM.Audit", "VM.Config.Disk"}},
		{Path: "/storage/" + boot, Privs: []string{"Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.Audit"}},
	}
}

// KubeMintPrivileges is what the portal token must hold, per ACL path, to mint the tenant clusters' tokens
// (MintClusterTokens): a token create wants User.Modify on a group of the token's user, an ACL write
// Permissions.Modify on its path, or on a pool Pool.Allocate and every privilege of the role written (ProxCloudCAPI;
// PVETemplateUser is VM.Audit and VM.Clone, both in it). /pool stands in for the tenant pools, as in
// PlatformPrivileges, and /sdn/zones/<zone> for the zone's vnets.
//
// The paths are the ones a mint writes, not their parents alone: an ACL row of the portal's user or token on a path
// replaces what the parent passes down, so a site with its own row on a store reads complete on /storage and is
// refused on the store (403 "Permission check failed (/storage/<store>, Permissions.Modify|Datastore.Allocate)").
// stores are the stores a tenant cluster's token gets a row on: the boot stores, the ISO store, and the import store,
// whose row ManagedACLs writes itself. zones are the zones of the tenants' networks. The parents stay in the list for
// what a provider names later.
func KubeMintPrivileges(stores, zones []string) []PrivCheck {
	mint := ManagedRoles[2].Privs
	checks := []PrivCheck{
		{Path: "/access/groups/" + KubeMintGroup, Privs: ManagedRoles[3].Privs},
		{Path: "/pool", Privs: slices.Concat([]string{"Pool.Allocate"}, ManagedRoles[0].Privs)},
		{Path: "/pool/" + TemplatePool, Privs: []string{"Pool.Allocate", "VM.Audit", "VM.Clone"}},
		{Path: "/storage", Privs: mint},
		{Path: "/sdn/zones", Privs: mint},
		{Path: "/sdn/zones/localnetwork", Privs: mint},
		{Path: "/nodes", Privs: mint},
	}
	seen := map[string]bool{}
	for _, c := range checks {
		seen[c.Path] = true
	}
	add := func(parent string, names []string) {
		for _, n := range names {
			if path := parent + n; n != "" && !seen[path] {
				seen[path] = true
				checks = append(checks, PrivCheck{Path: path, Privs: mint})
			}
		}
	}
	add("/storage/", stores)
	add("/sdn/zones/", zones)
	return checks
}

// KubeMintShadowed is what the Check adds, once, to a privileges:kubemint row that names a single store or zone: why
// the parent's grant does not reach it, what the script does about it, and what it does not.
const KubeMintShadowed = "On /storage/<store> and /sdn/zones/<zone>: a tenant cluster's token gets its ACL row on that path, and a cluster create that needs it is refused (409) until this is fixed. " +
	"The cause is an ACL row of the portal's user or token on that very path: in Proxmox it replaces the " + KubeMintRole + " role the parent path passes down. " +
	"The script finds every such row and writes " + KubeMintRole + " next to it, for the user or token that holds the row. " +
	"It does not find a row the portal's user holds through a group, and does not write the provider's import store when the settings name another: " +
	"if a line stays after the script ran, see docs/proxmox-permissions.md (\"A row of the portal's own on a store or a zone\") and docs/managed-services.md."

// KubeMintForbidden is what the portal token must hold nowhere, per ACL path (HeldPrivileges): User.Modify on
// /access/groups reaches every user of the cluster, and Permissions.Modify on any of the three lets the token write
// itself that row; Permissions.Modify on /pool lets it write any role on /pool itself. Sites set up before
// KubeMintGroup hold ProxCloudKubeMint on /access/groups and on /pool.
var KubeMintForbidden = []PrivCheck{
	{Path: "/", Privs: []string{"User.Modify", "Permissions.Modify"}},
	{Path: "/access", Privs: []string{"User.Modify", "Permissions.Modify"}},
	{Path: "/access/groups", Privs: []string{"User.Modify", "Permissions.Modify"}},
	{Path: "/pool", Privs: []string{"Permissions.Modify"}},
}

// KubeMintGroupProblems names each of KubeMintGroupMembers that is not in KubeMintGroup, with the command that puts
// it there. PVE lets the token create and delete tokens for the members of that group alone ("userid-group"), so a
// user outside it makes every cluster create or release fail with 403 while the token's privileges read complete.
// GET /access/users/{user} passes the same check: 403 is a user the token does not reach through any group.
func (c *Client) KubeMintGroupProblems(ctx context.Context) ([]string, error) {
	var out []string
	for _, u := range KubeMintGroupMembers {
		var got struct {
			Groups []string `json:"groups"`
		}
		err := c.get(ctx, "/access/users/"+u, nil, &got)
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
			err, got.Groups = nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(got.Groups, KubeMintGroup) {
			out = append(out, u+" is not in the group "+KubeMintGroup+", so the portal token cannot create or delete its tokens: pveum user modify "+u+" --groups "+KubeMintGroup+" --append 1")
		}
	}
	return out, nil
}

// KubeMintOldPaths are the paths where earlier versions granted KubeMintRole to the portal's user and token and this
// one does not: ManagedSetupScript and installer stage 10 delete exactly those rows.
var KubeMintOldPaths = []string{"/access/groups", "/pool"}

// KubeMintNarrowing is what to tell the operator of a site where HeldPrivileges(KubeMintForbidden) names something.
const KubeMintNarrowing = "with User.Modify or Permissions.Modify on /, /access or /access/groups a stolen portal token can create an API token for any user of the cluster, root@pam included; " +
	"with Permissions.Modify on /pool it can write any role on every pool. " +
	"Run the managed-services script again as root on a node (GET /api/v1/admin/setup/proxmox-script?managedServices=true&bootStorage=<store>, or step 2 of the Managed services page; an installer site in split mode: make upgrade, stage 10): " +
	"it grants " + KubeTokenRole + " on /access/groups/" + KubeMintGroup + " instead and removes the " + KubeMintRole + " rows on /access/groups and /pool. " +
	"If this still fails afterwards, another row grants it: pveum acl list | grep -F '<the portal user>', then pveum acl delete <path> --users|--tokens '<id>' --roles <role> for a row on /, /access, /access/groups or /pool with a role other than " + PlatformRole + " (docs/proxmox-permissions.md)"

// PlatformRolePrivileges is the privilege list of PlatformRole: everything PlatformPrivileges asks for, once.
func PlatformRolePrivileges() []string {
	var out []string
	for _, chk := range PlatformPrivileges {
		for _, p := range chk.Privs {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// Permissions returns the calling token's effective privileges on path
// (GET /access/permissions?path=…; a token may always read its own).
// Lab-verified (PVE 9.2): a path with no ACL of its own reports the inherited privileges
// and a privsep token gets the user∩token set.
func (c *Client) Permissions(ctx context.Context, path string) (map[string]bool, error) {
	var out map[string]map[string]any // priv → propagate flag
	if err := c.get(ctx, "/access/permissions", formVals{"path": path}.values(), &out); err != nil {
		return nil, err
	}
	privs := map[string]bool{}
	for p := range out[path] {
		privs[p] = true
	}
	return privs, nil
}

// MissingPrivileges checks each path and returns one line per path that lacks
// privileges, e.g. "SDN.Allocate, SDN.Use on /sdn". Empty means all present.
func (c *Client) MissingPrivileges(ctx context.Context, checks []PrivCheck) ([]string, error) {
	return c.privileges(ctx, checks, false)
}

// HeldPrivileges is the opposite: one line per path where the token holds any of the privileges named.
func (c *Client) HeldPrivileges(ctx context.Context, checks []PrivCheck) ([]string, error) {
	return c.privileges(ctx, checks, true)
}

func (c *Client) privileges(ctx context.Context, checks []PrivCheck, held bool) ([]string, error) {
	var out []string
	for _, chk := range checks {
		have, err := c.Permissions(ctx, chk.Path)
		if err != nil {
			return nil, err
		}
		var miss []string
		for _, p := range chk.Privs {
			if have[p] == held {
				miss = append(miss, p)
			}
		}
		if len(miss) > 0 {
			out = append(out, PrivCheck{Path: chk.Path, Privs: miss}.String())
		}
	}
	return out, nil
}
