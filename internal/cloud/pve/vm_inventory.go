package pve

// VM inventory is a proof for ONE read/reconcile, using the provider's configured
// credential only. Pool GET and cluster/resources both filter invisible VMs.
// Positive members suffice for ordinary refreshes; an omission needs the VMID to
// be free in the whole cluster, never a grace period, root reader or Pool.Audit alone.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/mutex-solutions/proxcloud/internal/cloud"
)

const vmUUIDKey = "pveUUID"

type vmInventory struct {
	svc            *Service
	project        string
	page           []ClusterResource
	pool           *PoolInfo
	configs        map[int]VMConfig
	nodes          []string
	online         map[string]bool
	verified       bool
	addressUnknown map[int]bool
	wholeCluster   bool // the proof is about every VM of the cluster, not the project's alone (ProveVMAndAddressUnused)
}

// ErrListNameLags is the one reason a VM inventory cannot be proved that passes by itself within seconds: Proxmox
// refreshes a VM's name in /cluster/resources only with its status broadcast, so after a rename (the last step of a
// server create, building.go) the list and the config disagree until the next one.
var ErrListNameLags = errors.New("VM name in the cluster list disagrees with its config")

func vmInventoryError(typ, id, reason string, cause error) error {
	return &cloud.InventoryUntrustedError{Type: typ, ExternalID: id, Reason: reason, Err: cause}
}

type passReadsKey struct{}

// passReads holds the answers one pass has read once (see WithPassReads).
type passReads struct {
	mu   sync.Mutex
	raws map[string]json.RawMessage
}

// WithPassReads lets one pass of the per-minute state sampler read each VM's config and pending list, and each
// /access/permissions path, once. Its SERVER and IMAGE inventories and its incident observation prove the same VMs,
// each before and after: six reads of every VM a pass (about 80 GETs a minute for three VMs on a site). Every proof
// still reads the census itself (VM page, pool, nodes, cluster status, ACL tree, free VMIDs), so a VM that appears,
// goes, moves, locks, changes name, tags, size or power, or that the token stops seeing, during the pass still fails
// its project's proof. An edit of a config alone, or a role edited without an ACL change (a permission answer), during
// the pass is read by the next pass: the node observation's second authority check then compares the ACL tree only. The
// 15-minute sync runs without it, and the public IP release proof reads everything fresh (freshReads).
func WithPassReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, passReadsKey{}, &passReads{raws: map[string]json.RawMessage{}})
}

// freshReads drops the pass's answers: a proof that frees something reads everything again.
func freshReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, passReadsKey{}, (*passReads)(nil))
}

// passGet is c.get into a raw message, answered from the pass's reads for a VM's config or pending list and for a
// permission path. Only answers are kept, never errors: a failed read is read again.
func (c *Client) passGet(ctx context.Context, path string, q url.Values) (json.RawMessage, error) {
	var raw json.RawMessage
	pr, _ := ctx.Value(passReadsKey{}).(*passReads)
	vm := strings.Contains(path, "/qemu/") && (strings.HasSuffix(path, "/config") || strings.HasSuffix(path, "/pending"))
	if pr == nil || !vm && path != "/access/permissions" {
		err := c.get(ctx, path, q, &raw)
		return raw, err
	}
	key := fmt.Sprintf("%p %s?%s", c, path, q.Encode())
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if kept, ok := pr.raws[key]; ok {
		return kept, nil
	}
	if err := c.get(ctx, path, q, &raw); err != nil {
		return nil, err
	}
	pr.raws[key] = raw
	return raw, nil
}

// inventoryRead rejects a missing/null data envelope as well as wrong JSON types.
func (c *Client) inventoryRead(ctx context.Context, path string, q url.Values, out any) error {
	raw, err := c.passGet(ctx, path, q)
	if err != nil {
		return err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return errors.New("inventory data is missing")
	}
	return json.Unmarshal(raw, out)
}

func (c *Client) inventoryVMPage(ctx context.Context, pool string) ([]ClusterResource, error) {
	var entries []json.RawMessage
	if err := c.inventoryRead(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &entries); err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, errors.New("VM inventory is not an array")
	}
	page := make([]ClusterResource, 0, len(entries))
	seen := map[int]bool{}
	for _, entry := range entries {
		var r ClusterResource
		if err := json.Unmarshal(entry, &r); err != nil {
			return nil, err
		}
		if r.Pool == pool && r.Type == "qemu" {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(entry, &fields); err != nil {
				return nil, err
			}
			if raw, present := fields["template"]; present {
				var flag int
				if string(raw) == "null" || json.Unmarshal(raw, &flag) != nil || (flag != 0 && flag != 1) {
					return nil, errors.New("template classification is malformed")
				}
			}
			// "paused" is what Proxmox lists for a VM someone paused, and for every VM of a suspended project
			// (drill N3-5): a state as known as the other two.
			if r.Status != "running" && r.Status != "stopped" && r.Status != "paused" && !startedForBackup(r) {
				return nil, fmt.Errorf("the status of VM %d on node %s is unknown (%q)", r.VMID, r.Node, r.Status)
			}
			for _, k := range []string{"maxcpu", "maxmem", "maxdisk"} {
				var n float64
				raw, ok := fields[k]
				if !ok || string(raw) == "null" || json.Unmarshal(raw, &n) != nil || n < 0 || (k != "maxdisk" && n == 0) {
					return nil, errors.New("project VM dimensions incomplete")
				}
			}
		}
		page = append(page, r)
		if (r.Type != "qemu" && r.Type != "lxc") || r.VMID <= 0 || seen[r.VMID] || r.ID != r.Type+"/"+strconv.Itoa(r.VMID) || r.Node == "" || strings.ContainsAny(r.Node, "/\\\x00") {
			return nil, errors.New("invalid or duplicate VM identity")
		}
		seen[r.VMID] = true
	}
	return page, nil
}

// startedForBackup: Proxmox starts a stopped VM without running its guest to back it up, and lists it as "prelaunch".
func startedForBackup(r ClusterResource) bool { return r.Status == "prelaunch" && r.Lock == "backup" }

// lockKeepsConfig: the locks under which a VM's current config, its identity, node and disks included, stays what it
// was: a backup and a snapshot only read it. Every other lock is of something that writes or replaces the VM (create,
// clone, restore, rollback, migrate, disk move): what is read then may be half of it, or another VM's.
func lockKeepsConfig(lock string) bool {
	return lock == "backup" || lock == "snapshot" || lock == "snapshot-delete"
}

// vmPageManifest is what two reads of the page must agree on for one pool ("" = every VM of the cluster) and for the
// VMIDs of evidence, in whatever pool. A project's proof compares its own pool: a VM of another project that starts,
// locks or dies meanwhile is no reason to distrust it, unless the proof rests on that VM (vmGone).
func vmPageManifest(page []ClusterResource, pool string, evidence map[int]string) string {
	// Ignore counters: they change between two valid reads. Identity, ownership,
	// shape and readiness must agree (including migrations/template conversion).
	rows := make([]string, 0, len(page))
	for _, r := range page {
		if _, used := evidence[r.VMID]; pool != "" && r.Pool != pool && !used {
			continue
		}
		rows = append(rows, fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s|%s|%g|%d|%d", r.ID, r.Node, r.Pool, r.Name, r.Template, r.Tags, r.Lock, r.Status, r.MaxCPU, r.MaxMem, r.MaxDisk))
	}
	slices.Sort(rows)
	return strings.Join(rows, "\n")
}

// readVMInventory reads what one project's proof rests on. The sampler's proof (isSampled) takes a VM a backup or a
// snapshot has locked (lockKeepsConfig): it goes on running and is billed. The full sync does not: it also reads the
// VM's snapshots and disks, which those tasks change.
func (s *Service) readVMInventory(ctx context.Context, project, typ string, sampled []ClusterResource, isSampled bool) (*vmInventory, error) {
	bad := func(err error) (*vmInventory, error) {
		return nil, vmInventoryError(typ, "", "cannot prove VM inventory; cached rows retained", err)
	}
	for _, r := range sampled { // said first: the page below keeps such a VM as last seen for minutes (markNodeDown)
		if r.Pool == s.PoolFor(project) && r.NodeDown {
			return bad(fmt.Errorf("node %s of VM %d is not online", r.Node, r.VMID))
		}
	}
	page, err := s.C.inventoryVMPage(ctx, s.PoolFor(project))
	if err != nil {
		return bad(err)
	}
	if isSampled && vmPageManifest(page, s.PoolFor(project), nil) != vmPageManifest(sampled, s.PoolFor(project), nil) {
		return bad(errors.New("sample changed or was incomplete"))
	}
	pool, err := s.holderPool(ctx, s.PoolFor(project))
	if err != nil {
		return bad(err)
	}
	var nodes []Node
	if err = s.C.inventoryRead(ctx, "/nodes", nil, &nodes); err != nil || len(nodes) == 0 {
		return bad(errors.Join(err, errors.New("node inventory is unknown")))
	}
	online := map[string]bool{}
	names := []string{}
	seenNodes := map[string]bool{}
	for _, n := range nodes {
		if n.Node == "" || strings.ContainsAny(n.Node, "/\\\x00") || seenNodes[n.Node] {
			return bad(errors.New("invalid node identity"))
		}
		seenNodes[n.Node] = true
		online[n.Node] = n.Status == "online"
		names = append(names, n.Node)
	}
	inv := &vmInventory{svc: s, project: project, page: page, pool: pool, configs: map[int]VMConfig{}, nodes: names, online: online, addressUnknown: map[int]bool{}}
	members := map[int]PoolMember{}
	for _, m := range pool.Members {
		if m.Type == "qemu" || m.Type == "lxc" {
			members[m.VMID] = m
		}
	}
	for _, r := range page {
		if r.Pool != pool.PoolID {
			continue
		}
		m, ok := members[r.VMID]
		if !ok || m.Type != r.Type || m.Node != r.Node {
			return bad(errors.New("pool and VM page disagree"))
		}
		delete(members, r.VMID)
		if r.Type != "qemu" {
			continue
		}
		if r.Lock != "" && !(isSampled && lockKeepsConfig(r.Lock)) {
			return bad(fmt.Errorf("VM %d is locked (%s)", r.VMID, r.Lock))
		}
		if !online[r.Node] || rowUnread(r) || r.Status == "unknown" {
			return bad(fmt.Errorf("VM %d on node %s is offline or unreadable", r.VMID, r.Node))
		}
		if err := s.C.vmInventoryPermission(ctx, "/vms/"+strconv.Itoa(r.VMID), "VM.Audit", false); err != nil {
			return bad(err)
		}
		cfg, err := s.inventoryCurrentConfig(ctx, r.Node, r.VMID, r.Lock)
		if err != nil {
			if r.Name != "" {
				return bad(fmt.Errorf("server %s (VM %d): %w", r.Name, r.VMID, err))
			}
			return bad(fmt.Errorf("VM %d: %w", r.VMID, err))
		}
		if err := validVMInventoryConfig(cfg); err != nil {
			return bad(err)
		}
		id := vmConfigUUID(cfg)
		if _, err := uuid.Parse(id); err != nil || id == uuid.Nil.String() || cfg.Int("template") != r.Template || cfg.Str("tags") != r.Tags {
			return bad(errors.New("VM config identity or shape disagrees with page"))
		}
		if cfg.Str("name") != r.Name {
			return bad(fmt.Errorf("%w (vm %d)", ErrListNameLags, r.VMID))
		}
		if restoreCutDown(cfg) {
			return bad(errors.New("restore/create configuration incomplete"))
		}
		inv.configs[r.VMID] = cfg
	}
	if len(members) != 0 {
		return bad(errors.New("pool contains a VM missing from the page"))
	}
	return inv, nil
}

func vmConfigUUID(cfg VMConfig) string {
	for _, kv := range splitCommaKV(cfg.Str("smbios1")) {
		if kv[0] == "uuid" {
			return kv[1]
		}
	}
	return ""
}

// KeepRowIdentity copies into fresh, a SERVER row's data built by ServerData, what only the sync reads from the VM's
// config and stored already holds: the VM's smbios uuid, and the identity taken from `meta` for a VM without a stamp
// tag. A refresh of the row after an action (or a look at the server) used to drop both until the next full sync:
// in between, a VMID that changed hands was not told from the old VM (Superseded needs both uuids) and a sampled sync
// could not use its sample for the row. It also keeps a power task's fault (CarryServerFault): only the power task
// runner writes it and no fresh read of the VM knows it.
func KeepRowIdentity(stored, fresh map[string]any) {
	for _, k := range []string{vmUUIDKey, dataIdentity} {
		if v, had := stored[k]; had {
			if _, has := fresh[k]; !has {
				fresh[k] = v
			}
		}
	}
	CarryServerFault(stored, fresh)
	// Only a rollback or a restore changes the cards of a server; the next full sync reads them.
	old, _ := stored["server"].(map[string]any)
	if srv, _ := fresh["server"].(map[string]any); srv != nil && old["gpu"] != nil {
		srv["gpu"] = old["gpu"]
	}
}

func vmRowUUID(cr *cloud.CloudResource) string {
	d := cr.Data
	if cr.Type == cloud.TypeVolume {
		d, _ = d["volume"].(map[string]any)
	}
	id, _ := d[vmUUIDKey].(string)
	return id
}
func vmUUIDChanged(old, fresh *cloud.CloudResource) bool {
	a, b := vmRowUUID(old), vmRowUUID(fresh)
	return a != "" && b != "" && a != b
}

func vmRowID(cr *cloud.CloudResource) (int, error) {
	if cr.Type == cloud.TypeVolume {
		d, _ := cr.Data["volume"].(map[string]any)
		id := intOf(d["vmid"])
		if id > 0 {
			return id, nil
		}
		return 0, errors.New("volume carrier identity unknown")
	}
	id, err := strconv.Atoi(cr.ExternalID)
	if err != nil || id <= 0 {
		return 0, errors.New("VM identity unknown")
	}
	return id, nil
}
func (v *vmInventory) row(id int) *ClusterResource {
	for i := range v.page {
		if v.page[i].VMID == id {
			return &v.page[i]
		}
	}
	return nil
}

// completeVMVisibility proves that the token sees EVERY guest of the cluster. Only
// the public IP release needs that (another guest's NIC can hold the address);
// row retirement does not (vmGone). It reads the FULL ACL tree only after self
// Sys.Audit on /access. The all-permissions map omits NoAccess, so it cannot
// replace this. The documented grants have neither that nor an ACL on /vms.
func (c *Client) completeVMVisibility(ctx context.Context) (string, error) {
	if err := c.vmInventoryPermission(ctx, "/access", "Sys.Audit", false); err != nil {
		return "", err
	}
	var acls []ACLEntry
	if err := c.inventoryRead(ctx, "/access/acl", nil, &acls); err != nil || acls == nil {
		return "", errors.Join(err, errors.New("full ACL tree unknown"))
	}
	paths := map[string]string{"/vms": "VM.Audit", "/pool": "VM.Audit", "/nodes": "Sys.Audit"}
	for _, a := range acls {
		if a.Path == "" || a.RoleID == "" || a.Type == "" || a.UGID == "" || (a.Propagate != 0 && a.Propagate != 1) {
			return "", errors.New("malformed ACL tree")
		}
		for _, root := range []string{"/vms/", "/pool/", "/nodes/"} {
			if strings.HasPrefix(a.Path, root) {
				priv := "VM.Audit"
				if root == "/nodes/" {
					priv = "Sys.Audit"
				}
				paths[a.Path] = priv
			}
		}
	}
	for p, priv := range paths {
		if err := c.vmInventoryPermission(ctx, p, priv, true); err != nil {
			return "", err
		}
	}
	if err := c.vmInventoryPermission(ctx, "/access", "Sys.Audit", false); err != nil {
		return "", err
	}
	rows := make([]string, 0, len(acls))
	for _, a := range acls {
		rows = append(rows, fmt.Sprintf("%s|%s|%s|%s|%d", a.Path, a.Type, a.UGID, a.RoleID, a.Propagate))
	}
	slices.Sort(rows)
	h := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(h[:]), nil
}

// verify validates ALL listed/cached decisions before Reconcile does ANY write.
// A single unknown member invalidates the whole resource-type/project scope.
func (v *vmInventory) verify(ctx context.Context, typ string, cached, listed []cloud.CloudResource) error {
	bad := func(id, reason string, err error) error { return vmInventoryError(typ, id, reason, err) }
	if v == nil {
		return bad("", "VM proof unavailable", nil)
	}
	if v.svc.HolderOperations != nil {
		op, err := v.svc.HolderOperations.Pending(ctx, v.svc.holderScope(v.project))
		if err != nil || op != nil {
			return bad("", "unresolved holder operation; retain inventory", err)
		}
	}
	fresh := map[string]*cloud.CloudResource{}
	for i := range listed {
		cr := &listed[i]
		if cr.ProjectID != v.project || cr.Type != typ || fresh[cr.ExternalID] != nil {
			return bad(cr.ExternalID, "invalid listed owner/type/identity", nil)
		}
		fresh[cr.ExternalID] = cr
		id, err := vmRowID(cr)
		if err != nil {
			return bad(cr.ExternalID, "listed carrier is unknown", err)
		}
		if v.configs[id] == nil || vmRowUUID(cr) != vmConfigUUID(v.configs[id]) {
			return bad(cr.ExternalID, "listed VM UUID not proved", nil)
		}
	}
	absent := map[int]string{} // VMID -> the SMBIOS UUID its cached rows agree on, "" when they do not
	retiring := false
	for i := range cached {
		cr := &cached[i]
		if cr.ProjectID != v.project {
			return bad(cr.ExternalID, "cached owner outside scope", nil)
		}
		if typ == cloud.TypeVolume && CSIClusterOf(cr.Data) != "" {
			if fresh[cr.ExternalID] != nil {
				return bad(cr.ExternalID, "CSI registry row collides with provider disk; retain exact row", nil)
			}
			continue
		}
		if cr.PendingCreate() {
			continue // no VM yet: its create job owns the row (KeepUnread)
		}
		if moveUnresolved(cr) {
			return bad(cr.ExternalID, "resource move is unresolved", nil)
		}
		id, err := vmRowID(cr)
		if err != nil {
			return bad(cr.ExternalID, "cached carrier is unknown", err)
		}
		if v.svc.SeedArtifacts != nil {
			pending, err := v.svc.SeedArtifacts.ServerMutationUnknown(ctx, v.svc.ServiceID, strconv.Itoa(id))
			if err != nil || pending {
				return bad(cr.ExternalID, "unresolved seed mutation", err)
			}
		}
		if cur := fresh[cr.ExternalID]; cur != nil {
			if typ == cloud.TypeServer && v.addressUnknown[id] && (vmRowUUID(cr) == "" || vmRowUUID(cr) == vmRowUUID(cur)) {
				oldSrv, _ := cr.Data["server"].(map[string]any)
				newSrv, _ := cur.Data["server"].(map[string]any)
				if addressesMissing(oldSrv["addresses"], newSrv["addresses"]) {
					return bad(cr.ExternalID, "guest address read unknown; retain exact previous row", nil)
				}
			}
			if vmUUIDChanged(cr, cur) || supersededByIdentity(cr, cur, func(d map[string]any) string {
				if typ == cloud.TypeVolume {
					d, _ = d["volume"].(map[string]any)
				}
				id, _ := d[dataIdentity].(string)
				return id
			}) {
				retiring = true
			}
			continue
		}
		r := v.row(id)
		if r != nil && r.Pool == v.pool.PoolID && v.configs[id] != nil {
			// Positive template/holder conversion or a removed disk in an unlocked,
			// current config is not absence. Disk migrations/restore are fenced above.
			// A disk of the VM that took the number has the same name and is another disk.
			if typ == cloud.TypeVolume {
				sameVM := vmRowUUID(cr) == "" || vmRowUUID(cr) == vmConfigUUID(v.configs[id])
				if sameVM && configHasVolume(v.configs[id], cr.ExternalID) {
					return bad(cr.ExternalID, "disk still exists", nil)
				}
			}
			retiring = true
			continue
		}
		if was, seen := absent[id]; seen && was != vmRowUUID(cr) {
			absent[id] = ""
		} else {
			absent[id] = vmRowUUID(cr)
		}
	}
	// Retirement needs no view of other pools. A changed identity is read from a
	// VM the token sees; an omission is proved by the VMID being free in the whole
	// cluster, which /cluster/nextid answers whatever this token may audit.
	if retiring || len(absent) > 0 {
		for _, node := range v.nodes {
			if !v.online[node] {
				return bad("", "absence cannot be proved while a node is offline", nil)
			}
		}
		if err := v.completeNodes(ctx); err != nil {
			return bad("", "complete online node membership required for retirement", err)
		}
		for id, uuid := range absent {
			if err := v.vmGone(ctx, typ, id, uuid); err != nil {
				return err
			}
		}
	}
	var nodes []Node
	if err := v.svc.C.inventoryRead(ctx, "/nodes", nil, &nodes); err != nil || len(nodes) != len(v.nodes) {
		return bad("", "node census changed during proof", err)
	}
	for _, n := range nodes {
		was, ok := v.online[n.Node]
		if !ok || was != (n.Status == "online") {
			return bad("", "node readiness changed during proof", nil)
		}
	}
	compared := v.pool.PoolID
	if v.wholeCluster {
		compared = ""
	}
	page, err := v.svc.C.inventoryVMPage(ctx, v.pool.PoolID)
	if err != nil || vmPageManifest(page, compared, absent) != vmPageManifest(v.page, compared, absent) {
		return bad("", "VM census changed during proof", err)
	}
	pool, err := v.svc.holderPool(ctx, v.pool.PoolID)
	if err != nil || !sameVMPool(v.pool, pool) {
		return bad("", "pool membership changed during proof", err)
	}
	for id, cfg := range v.configs {
		r := v.row(id)
		now, err := v.svc.inventoryCurrentConfig(ctx, r.Node, id, r.Lock)
		if err != nil || !reflect.DeepEqual(cfg, now) {
			return bad(strconv.Itoa(id), "VM configuration changed during proof", err)
		}
		if err := v.svc.C.vmInventoryPermission(ctx, "/vms/"+strconv.Itoa(id), "VM.Audit", false); err != nil {
			return bad(strconv.Itoa(id), "VM.Audit revoked during proof", err)
		}
	}
	if retiring || len(absent) > 0 {
		if err := v.completeNodes(ctx); err != nil {
			return bad("", "node membership changed during proof", err)
		}
		for id, uuid := range absent {
			if err := v.vmGone(ctx, typ, id, uuid); err != nil {
				return err
			}
		}
	}
	v.verified = true
	return nil
}

// moveUnresolved reports a row whose disk or VM the portal is moving: where it is now is not known.
func moveUnresolved(cr *cloud.CloudResource) bool {
	d, _ := cr.Data["volume"].(map[string]any)
	return cr.MovingSince != nil || cr.Data["volumeMovingSince"] != nil || d["volumeMovingSince"] != nil || d["holderCarrier"] != nil
}
func strInventory(v any) string { s, _ := v.(string); return s }
func sameVMPool(a, b *PoolInfo) bool {
	if a == nil || b == nil || a.PoolID != b.PoolID {
		return false
	}
	x, y := slices.Clone(a.Members), slices.Clone(b.Members)
	slices.SortFunc(x, func(a, b PoolMember) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(y, func(a, b PoolMember) int { return strings.Compare(a.ID, b.ID) })
	return slices.Equal(x, y)
}

// vmGone proves that the VM of a cached row is gone: no guest anywhere in the
// cluster holds its VMID, or the guest that holds it is one the token reads and
// has another SMBIOS UUID (Proxmox hands out the lowest free VMID, so a VM of
// another project takes the number). A VMID held by a guest the token cannot
// see keeps the row: a VM moved out of the project pool or hidden by an ACL is
// still this portal's, and the token cannot tell it from a foreign guest. The
// holder's config is read at each call, not from the pass's answers: a row is
// archived on it.
func (v *vmInventory) vmGone(ctx context.Context, typ string, id int, uuid string) error {
	ext := strconv.Itoa(id)
	if r := v.row(id); r != nil {
		cfg, err := v.svc.inventoryCurrentConfig(freshReads(ctx), r.Node, id, "")
		if now := vmConfigUUID(cfg); err != nil || r.Type != "qemu" || uuid == "" || now == "" || now == uuid {
			return vmInventoryError(typ, ext, "VM exists outside the expected pool; owner transition needs operator reconciliation", err)
		}
		return nil
	}
	free, err := v.svc.C.VMIDFree(ctx, id)
	if err != nil {
		return vmInventoryError(typ, ext, "cannot read whether the VMID is free", err)
	}
	if free {
		return nil
	}
	// Name what the token is missing: its project pool, or this one VMID.
	cause := v.svc.C.vmInventoryPermission(ctx, "/pool/"+v.pool.PoolID, "VM.Audit", true)
	if cause == nil {
		cause = fmt.Errorf("configured token has no VM.Audit on /vms/%d, which is not a visible member of pool %s", id, v.pool.PoolID)
	}
	return vmInventoryError(typ, ext, "a guest this token cannot see holds the VMID", cause)
}

func (p *ServerSyncProvider) VerifyInventory(ctx context.Context, cached, listed []cloud.CloudResource) error {
	return p.inventory.verify(ctx, cloud.TypeServer, cached, listed)
}
func (p *VolumeSyncProvider) VerifyInventory(ctx context.Context, cached, listed []cloud.CloudResource) error {
	return p.inventory.verify(ctx, cloud.TypeVolume, cached, listed)
}
func (p *ImageSyncProvider) VerifyInventory(ctx context.Context, cached, listed []cloud.CloudResource) error {
	return p.inventory.verify(ctx, cloud.TypeImage, cached, listed)
}

// Config payloads are open-ended, but destructive disk omission must never be
// inferred from a null/object/number that VMConfig.Str silently turns into "".
func validVMInventoryConfig(cfg VMConfig) error {
	if value, present := cfg["template"]; present {
		raw, err := json.Marshal(value)
		var flag int
		if err != nil || string(raw) == "null" || json.Unmarshal(raw, &flag) != nil || (flag != 0 && flag != 1) {
			return errors.New("VM template classification is malformed")
		}
	}
	for _, key := range []string{"name", "smbios1", "tags", "lock"} {
		if val, present := cfg[key]; present {
			if _, ok := val.(string); !ok {
				return fmt.Errorf("VM config %s is malformed", key)
			}
		}
	}
	for key, val := range cfg {
		if _, disk := diskSlotPrefix(key); !disk {
			continue
		}
		text, ok := val.(string)
		if !ok || text == "" {
			return fmt.Errorf("VM disk %s has unknown configuration", key)
		}
		vol := diskVol(text)
		if vol != "none" && !strings.Contains(vol, ":") {
			return fmt.Errorf("VM disk %s volume identity unknown", key)
		}
	}
	return nil
}

// /nodes can itself be consistently filtered/partial. Cluster membership is an
// independent census under existing Sys.Audit on /; both sources must agree.
func (v *vmInventory) completeNodes(ctx context.Context) error {
	if err := v.svc.C.vmInventoryPermission(ctx, "/", "Sys.Audit", false); err != nil {
		return err
	}
	var members []struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Online  *int   `json:"online"`
		Quorate *int   `json:"quorate"`
	}
	if err := v.svc.C.inventoryRead(ctx, "/cluster/status", nil, &members); err != nil || len(members) == 0 {
		return errors.Join(err, errors.New("cluster membership unknown"))
	}
	seen := map[string]bool{}
	for _, m := range members {
		if m.Type == "cluster" {
			if m.Quorate == nil || *m.Quorate != 1 {
				return errors.New("cluster is not quorate")
			}
			continue
		}
		if m.Type != "node" || m.Name == "" || seen[m.Name] || m.Online == nil || *m.Online != 1 || !v.online[m.Name] {
			return errors.New("cluster node membership unknown or offline")
		}
		seen[m.Name] = true
	}
	if len(seen) != len(v.nodes) {
		return errors.New("node list is incomplete")
	}
	return nil
}

// The flag is propagation, not a grant boolean: 0/false still grants the exact
// path. Unknown JSON or a missing flag is not evidence of effective permission.
func (c *Client) vmInventoryPermission(ctx context.Context, path, priv string, propagate bool) error {
	var perms map[string]map[string]json.RawMessage
	if err := c.inventoryRead(ctx, "/access/permissions", url.Values{"path": {path}}, &perms); err != nil {
		return err
	}
	raw, ok := perms[path][priv]
	if !ok && perms != nil {
		return &missingPrivilegeError{path: path, priv: priv}
	}
	flag := string(raw)
	if flag != "0" && flag != "1" && flag != "false" && flag != "true" {
		return fmt.Errorf("configured token cannot prove %s on %s", priv, path)
	}
	if propagate && flag != "1" && flag != "true" {
		return &missingPrivilegeError{path: path, priv: priv, propagated: true}
	}
	return nil
}

// missingPrivilegeError is PVE answering the token's own permissions without priv on path: a grant
// to repair (visibility untrusted), not malformed data.
type missingPrivilegeError struct {
	path, priv string
	propagated bool
}

func (e *missingPrivilegeError) Error() string {
	if e.propagated {
		return fmt.Sprintf("configured token cannot prove propagated %s on %s", e.priv, e.path)
	}
	return fmt.Sprintf("configured token cannot prove %s on %s", e.priv, e.path)
}
