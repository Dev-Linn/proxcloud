package admin

import (
	"context"
	"net/http"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// dnscredentials.go: the DNS tokens of the site itself, rows with the owner dnsnames.Site beside those of the projects.

// SetDNSCredentials wires the DNS tokens. nil → their routes answer 503.
func (h *Handler) SetDNSCredentials(c *dnsnames.Credentials) { h.dnsCreds = c }

// dnsCredentialGate: the site's tokens are for those who manage providers. The audit middleware records each change; a check is
// none and gets an event of its own, with its outcome.
func (h *Handler) dnsCredentialGate(w http.ResponseWriter, r *http.Request, _ bool) (*dnsnames.Access, bool) {
	if !h.require(w, r, externalServiceManagePerm) {
		return nil, false
	}
	return &dnsnames.Access{Credentials: h.dnsCreds, Owner: dnsnames.Site, Sub: adminActor(r),
		Allowed: func(context.Context) error { return nil },
		Audit: func(_ string, c *dnsnames.Credential, check *dnsnames.CheckResult) {
			if check != nil && h.audit != nil {
				h.audit.LogEvent(dnsCheckEvent(r, c, check))
			}
		}}, true
}

func dnsCheckEvent(r *http.Request, c *dnsnames.Credential, check *dnsnames.CheckResult) audit.AuditEvent {
	actor := adminActor(r)
	ev := audit.AdminEvent(actor, actor)
	ev.EventContext, ev.Action = audit.ContextPlatform, "CHECK"
	ev.ResourceType, ev.ResourceID, ev.ResourceDisplayName = "DNS_CREDENTIAL", c.ID, c.Name
	ev.ResourceMetadata = map[string]any{"zone": check.Zone, "record": check.Record}
	ev.Outcome = audit.OutcomeSuccess
	if !check.OK {
		ev.Outcome = audit.OutcomeFailure
	}
	if ev.Actor != nil {
		ev.Actor.IPAddress, ev.Actor.UserAgent = clientIP(r), r.UserAgent()
	}
	return ev
}
