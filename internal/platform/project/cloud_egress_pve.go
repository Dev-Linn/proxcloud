package project

// cloud_egress_pve.go — a Proxmox server's outbound filter (egressPolicy, pve/egress.go). Proxmox holds what is
// enforced; the egress record (collection server_egress_policies) holds what was asked: one document per server that
// was asked to be `deny`, written before the firewall and removed after it is open again. The cache row is neither:
// three paths replace its data with a fresh read, so a policy kept there would read `allow` after a missed carry and
// the sync would never put a reopened server back. The row's egressPolicy and egressEnforced are stamped from the
// record when a server is read, never stored.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const (
	serverEgressCollection = "server_egress_policies"
	egressAllow            = "allow"
	egressDeny             = "deny"
	// Audit actions of the sync's pass over filtered servers.
	auditEgressNotEnforced = "SERVER_EGRESS_NOT_ENFORCED"
	auditEgressDNSRule     = "SERVER_EGRESS_DNS_RULE_REWRITTEN"
)

// serverEgress is the record of a server that was asked to filter its outbound traffic. _id = <serviceId>/<vmid>.
type serverEgress struct {
	ID        string `json:"id"`
	ServiceID string `json:"serviceId"`
	ProjectID string `json:"projectId"`
	ServerID  string `json:"serverId"`
	// VMUUID is the VM's smbios uuid when it was asked: a vmid that changed hands is never filtered for the old VM.
	VMUUID string    `json:"vmUuid,omitempty"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	// Enforced is what the last read found: the firewall on, policy_out DROP, every NIC filtered.
	Enforced  bool       `json:"enforced"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

func egressStore(db *pgdoc.DB) *pgdoc.Store { return db.C(serverEgressCollection) }

func egressID(serviceID, serverID string) string { return serviceID + "/" + serverID }

// egressLockKey serializes the writers of one server's outbound policy: an action and the sync's repair.
func egressLockKey(serviceID, serverID string) string {
	return "server-egress:" + egressID(serviceID, serverID)
}

func egressRecords(ctx context.Context, db *pgdoc.DB, serviceID, projectID string) ([]serverEgress, error) {
	var recs []serverEgress
	err := egressStore(db).Find(ctx, pgdoc.M{"serviceId": serviceID, "projectId": projectID}, &recs)
	return recs, err
}

// errEgressNotEnforcing: rule A14, a filter is never promised where the site's firewall applies nothing.
func errEgressNotEnforcing() *httpx.HTTPError {
	return httpx.NewError(http.StatusConflict, http.StatusConflict,
		"The firewall of this site is not enforcing, so an outbound filter would not hold. Nothing was changed: ask the operator")
}

func egressRefused(es *externalservice.ExternalService) bool {
	st, known := es.PVEFirewallEnforced()
	return known && !st.OK
}

// egressPolicyOf reads egressPolicy from a request: "" or "allow" and "deny".
func egressPolicyOf(data map[string]any, required bool) (string, *httpx.HTTPError) {
	v, present := data["egressPolicy"]
	p, ok := v.(string)
	switch {
	case !present && !required:
		return egressAllow, nil
	case ok && (p == egressAllow || p == egressDeny):
		return p, nil
	}
	return "", httpx.BadRequest("egressPolicy must be allow or deny")
}

// pveSetEgressPolicy is SET_EGRESS_POLICY on a server. deny: the record, the platform's DNS rules, then policy_out
// DROP; a failed step answers an error and leaves the record, so the next sync finishes the tighter state. allow:
// policy_out ACCEPT first (a failure changes nothing), then the record and the platform's rules go. Rule A13.
func (h *Handler) pveSetEgressPolicy(ctx context.Context, w http.ResponseWriter, u *user.User, proj *Project, es *externalservice.ExternalService, ps *pve.Service, cr *cloud.CloudResource, data map[string]any) {
	if cr.Type != cloud.TypeServer {
		h.fail(w, httpx.BadRequest("SET_EGRESS_POLICY applies to a server"))
		return
	}
	policy, herr := egressPolicyOf(data, true)
	if herr != nil {
		h.fail(w, herr)
		return
	}
	if policy == egressDeny && egressRefused(es) {
		h.fail(w, errEgressNotEnforcing())
		return
	}
	srv, err := ps.EgressTarget(ctx, proj.ID, cr.ExternalID)
	if err != nil {
		h.fail(w, pveVolumeErr(err))
		return
	}
	db := h.cloud.DB()
	store := egressStore(db)
	id := egressID(es.ID, cr.ExternalID)
	_, lerr := db.WithAdvisoryLock(ctx, egressLockKey(es.ID, cr.ExternalID), false, func() error {
		if policy == egressAllow {
			if err = ps.AllowEgress(ctx, srv.Node, srv.VMID); err != nil {
				return nil
			}
			_, err = store.DeleteByID(ctx, id)
			return nil
		}
		now := time.Now().UTC()
		rec := serverEgress{ID: id, ServiceID: es.ID, ProjectID: proj.ID, ServerID: cr.ExternalID, VMUUID: srv.UUID, By: u.Sub, At: now}
		if err = store.Upsert(ctx, id, &rec); err != nil {
			return nil
		}
		if _, err = ps.DenyEgress(ctx, srv.Node, srv.VMID); err != nil {
			return nil
		}
		rec.Enforced, rec.CheckedAt = true, &now
		err = store.Upsert(ctx, id, &rec)
		return nil
	})
	if err == nil {
		err = lerr
	}
	if err != nil {
		h.fail(w, pveVolumeErr(err))
		return
	}
	h.cloudResourceAudit(u, proj, "SERVER_EGRESS_POLICY", policy, cr)
	h.stampServerEgress(ctx, proj.ID, []*cloud.CloudResource{cr})
	httpx.OK(w, map[string]any{"result": *cr})
}

// egressCreateStep is what a server create asks of CreateServer for its outbound policy: the record is written once
// the vmid and the VM's uuid are known, before any firewall write (nil for allow).
func (h *Handler) egressCreateStep(es *externalservice.ExternalService, proj *Project, u *user.User) func(context.Context, int, string) error {
	return func(ctx context.Context, vmid int, uuid string) error {
		id := egressID(es.ID, fmt.Sprint(vmid))
		now := time.Now().UTC()
		return egressStore(h.cloud.DB()).Upsert(ctx, id, &serverEgress{ID: id, ServiceID: es.ID, ProjectID: proj.ID,
			ServerID: fmt.Sprint(vmid), VMUUID: uuid, By: u.Sub, At: now, Enforced: true, CheckedAt: &now})
	}
}

// forgetStaleEgress drops the record of a vmid written before started. For a new server that is one still sitting on
// the vmid PVE just handed out: the vmid was free when the create started, so an older record is an earlier VM's (a
// create that died after writing it, or whose VM was left) and the new server's row would read deny from it. For a
// server that goes (a failed create, a delete) it is its own: a younger one is the next server's under that vmid. A
// failure is logged: the uuid check keeps a record left behind off any VM that reuses the vmid.
func (h *Handler) forgetStaleEgress(ctx context.Context, serviceID, serverID string, started time.Time) {
	filter := pgdoc.M{"_id": egressID(serviceID, serverID), "at": pgdoc.M{"$lt": started}}
	if _, err := egressStore(h.cloud.DB()).DeleteMany(ctx, filter); err != nil {
		slog.Error("pve: drop the outbound policy record of an earlier VM", "service", serviceID, "server", serverID, "err", err)
	}
}

// stampServerEgress puts egressPolicy (what was asked) and, on a filtered server, egressEnforced (whether the last
// read found it so) on server rows about to be answered. Never stored. A failed read stamps nothing.
func (h *Handler) stampServerEgress(ctx context.Context, projectID string, rows []*cloud.CloudResource) {
	if h.cloud == nil || h.cloud.DB() == nil {
		return
	}
	var recs []serverEgress
	if err := egressStore(h.cloud.DB()).Find(ctx, pgdoc.M{"projectId": projectID}, &recs); err != nil {
		slog.Warn("pve: read the outbound policy records", "project", projectID, "err", err)
		return
	}
	byID := map[string]serverEgress{}
	for _, r := range recs {
		byID[r.ID] = r
	}
	for _, cr := range rows {
		srv, ok := cr.Data["server"].(map[string]any)
		if cr.Type != cloud.TypeServer || !ok {
			continue
		}
		srv["egressPolicy"] = egressAllow
		delete(srv, "egressEnforced")
		if rec, ok := byID[egressID(cr.ServiceID, cr.ExternalID)]; ok {
			srv["egressPolicy"], srv["egressEnforced"] = egressDeny, rec.Enforced
		}
	}
}

func stampRows(rows []cloud.CloudResource) []*cloud.CloudResource {
	out := make([]*cloud.CloudResource, len(rows))
	for i := range rows {
		out[i] = &rows[i]
	}
	return out
}

// sgEgressNote is the answer of an outbound rule of a group: on how many of the servers that use the group it is in
// force. A server filters its outbound traffic only once it is set to deny, and a server set to deny that the last
// read did not find filtered (a repair pending, a deny that failed half-way) is not counted.
func (h *Handler) sgEgressNote(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, groupID string) string {
	const tail = "An outbound rule restricts a server's traffic only when the server's outbound policy is deny (SET_EGRESS_POLICY); DNS stays open on such a server and answers every name"
	vmids, err := ps.GroupServers(ctx, proj.ID, groupID)
	if err != nil {
		return tail
	}
	recs, err := egressRecords(ctx, h.cloud.DB(), es.ID, proj.ID)
	if err != nil {
		return tail
	}
	n := 0
	for _, vmid := range vmids {
		for _, r := range recs {
			if r.ServerID == fmt.Sprint(vmid) && r.Enforced {
				n++
			}
		}
	}
	return fmt.Sprintf("Enforced on %d of %d servers that use this group. %s", n, len(vmids), tail)
}

// ReconcileServerEgress is the sync's pass over the project's filtered servers (rule A9, the server part): each one
// with a record is read, and one that does not read as filtered (a restore of a backup taken before the flip, a hand
// edit) gets egressEnforced false, one audit row, and the tighter state written back in the same pass: the platform's
// rules, then policy_out DROP. A changed resolver rewrites the DNS rule, with an audit row. A server without a record
// is never read or written, and a server that cannot be read, or whose create has not finished, is left as it is.
func ReconcileServerEgress(ctx context.Context, db *pgdoc.DB, a *audit.Service, ps *pve.Service, serviceID, projectID string, now time.Time) error {
	recs, err := egressRecords(ctx, db, serviceID, projectID)
	if err != nil {
		return err
	}
	var errs []error
	for _, rec := range recs {
		var rerr error
		if _, err := db.WithAdvisoryLock(ctx, egressLockKey(serviceID, rec.ServerID), true, func() error {
			rerr = reconcileOneEgress(ctx, db, a, ps, rec, now)
			return nil
		}); err != nil {
			rerr = err
		}
		errs = append(errs, rerr)
	}
	return errors.Join(errs...)
}

func reconcileOneEgress(ctx context.Context, db *pgdoc.DB, a *audit.Service, ps *pve.Service, listed serverEgress, now time.Time) error {
	store := egressStore(db)
	// Read again under the lock: a server set back to allow (or deleted) since the list was read has no record, and
	// writing DROP and the record back would undo the tenant's change.
	var rec serverEgress
	if found, err := store.Get(ctx, listed.ID, &rec); err != nil || !found {
		return err
	}
	vm, err := ps.ResolveVM(ctx, rec.ProjectID, rec.ServerID)
	switch {
	// Tested first: ErrBuilding wraps ErrNotInProject, and a create writes its record before its build gets its name.
	case errors.Is(err, pve.ErrBuilding):
		return nil
	case errors.Is(err, pve.ErrNotInProject): // another project's pool holds the vmid: this server is gone
		_, err = store.DeleteByID(ctx, rec.ID)
		return err
	case err != nil:
		return err
	case vm == nil || vm.NodeDown || vm.StatusErr != nil:
		return nil // not read: nothing is changed on the word of an incomplete list
	}
	st, err := ps.ReadEgress(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	if rec.VMUUID != "" && st.UUID != "" && st.UUID != rec.VMUUID { // the vmid changed hands
		_, err = store.DeleteByID(ctx, rec.ID)
		return err
	}
	if st.Enforced && st.RulesMatch {
		if !rec.Enforced {
			rec.Enforced, rec.CheckedAt = true, &now
			return store.Upsert(ctx, rec.ID, &rec)
		}
		return nil
	}
	if !st.Enforced && rec.Enforced {
		egressAudit(ctx, a, rec, auditEgressNotEnforced, "the server's firewall did not read as filtered (policy_out DROP, firewall on, every NIC filtered); written back", now)
	}
	if st.Enforced && !st.RulesMatch {
		egressAudit(ctx, a, rec, auditEgressDNSRule, "the platform's DNS rule did not match the server's resolvers; written again", now)
	}
	_, derr := ps.DenyEgress(ctx, vm.Node, vm.VMID)
	rec.Enforced, rec.CheckedAt = st.Enforced, &now
	return errors.Join(derr, store.Upsert(ctx, rec.ID, &rec))
}

func egressAudit(ctx context.Context, a *audit.Service, rec serverEgress, action, msg string, now time.Time) {
	if a == nil {
		return
	}
	ev := audit.SystemEvent()
	ev.Action = action
	ev.ResourceType = cloud.TypeServer
	ev.ResourceID = rec.ServerID
	ev.ProjectID = rec.ProjectID
	ev.Outcome = audit.OutcomeFailure
	ev.ErrorMessage = msg
	ev.Timestamp = &now
	if err := a.Log(ctx, ev); err != nil {
		slog.Warn("pve: audit an outbound filter repair", "server", rec.ServerID, "err", err)
	}
}
