package project

import (
	"context"
	"net/http"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// cloud_dns_credentials.go: who may see and use the DNS tokens of a project. The routes are dnsnames.Routes.

// SetDNSCredentials wires the DNS tokens. nil → their routes answer 503.
func (h *Handler) SetDNSCredentials(c *dnsnames.Credentials) { h.dnsCreds = c }

// dnsCredentialGate: reading needs read access. Everything that stores, uses or removes a token needs api_access, not
// manage: with a token the project acts with somebody's credential at another company. A suspended project, or one on
// its way out, takes, changes and checks none; it may delete one. Its token still goes to the provider for one thing: to
// remove a test record an earlier check left, at that delete, in the maintenance job and when the project is deleted.
func (h *Handler) dnsCredentialGate(w http.ResponseWriter, r *http.Request, change bool) (*dnsnames.Access, bool) {
	perm := rbac.ProjectCloudResourceRead
	if change {
		perm = rbac.ProjectCloudResourceAPIAcc
	}
	u, ok := h.principal(w, r)
	if !ok {
		return nil, false
	}
	p, ok := h.project(w, r, u, perm)
	if !ok {
		return nil, false
	}
	if change && r.Method != http.MethodDelete && httpx.WriteError(w, refuseNewUsage(p)) {
		return nil, false
	}
	allowed := func(ctx context.Context) error {
		fresh, err := h.svc.GetProject(ctx, u.Sub, p.ID)
		if err != nil {
			return err
		}
		if err := h.policy.RequireProjectPermission(ctx, u.Sub, fresh, perm); err != nil {
			return err
		}
		return refuseNewUsage(fresh)
	}
	return &dnsnames.Access{Credentials: h.dnsCreds, Owner: p.ID, Sub: u.Sub, Allowed: allowed,
		Audit: func(action string, c *dnsnames.Credential, check *dnsnames.CheckResult) {
			ev := audit.ClientUserEvent(u.Sub, u.FullName())
			ev.EventContext, ev.Action, ev.ResourceType = audit.ContextProject, action, "DNS_CREDENTIAL"
			ev.OrganizationID, ev.ProjectID, ev.ResourceID, ev.ResourceDisplayName = p.OrganizationID, p.ID, c.ID, c.Name
			ev.ResourceMetadata = map[string]any{"name": c.Name, "provider": c.Provider, "zones": len(c.Zones)}
			ev.Outcome = audit.OutcomeSuccess
			if check != nil {
				ev.ResourceMetadata["zone"], ev.ResourceMetadata["record"] = check.Zone, check.Record
				if !check.OK {
					ev.Outcome = audit.OutcomeFailure
				}
			}
			h.audit.LogAsync(ev)
		}}, true
}
