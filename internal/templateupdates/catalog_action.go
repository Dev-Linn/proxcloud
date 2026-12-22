package templateupdates

// catalog_action.go — the admin-facing approval actions (design 7 API):
// approve / reject / reset of one catalog entry and the serial reset (6.3).
// The admin adapter enforces admin:service:manage and passes the actor from
// the request context; the audit event of every action commits in the same
// transaction as the state it reports (audit.NewRepo writes through the
// context's transaction like every other pgdoc store).

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// CatalogDecisionRequest is the snapshot the panel displayed. The route
// supplies the action and the package; the request context the actor. The
// first decision omits the revision; even a reset leaves a revision behind,
// so two open dialogs cannot silently overwrite one another.
type CatalogDecisionRequest struct {
	Serial             string `json:"serial"`
	Digest             string `json:"digest"`
	Revision           string `json:"revision,omitempty"`
	TrustHash          string `json:"trustHash,omitempty"`
	AcknowledgePreview bool   `json:"acknowledgePreview,omitempty"`
}

type CatalogDecisionResult struct {
	Package string `json:"package"`
	Action  string `json:"action"`
	Serial  string `json:"serial"`
}

var decisionRevision = regexp.MustCompile(`^[0-9a-f]{24}$`)

func (q CatalogDecisionRequest) valid(action string) bool {
	if _, ok := catalogStamp(q.Serial); !ok || !digestRE.MatchString(q.Digest) {
		return false
	}
	if q.Revision != "" && !decisionRevision.MatchString(q.Revision) {
		return false
	}
	switch action {
	case "approve", "reject":
		return hex64RE.MatchString(q.TrustHash) && (action == "approve" || !q.AcknowledgePreview)
	case "reset":
		// A removed entry has no current trust hash: reset the stored row.
		return q.TrustHash == "" && !q.AcknowledgePreview
	default:
		return false
	}
}

// DecideCatalogEntry changes only the local decision. It never enqueues an
// import or publishes an image; a subsequent status read shows the new state.
func (s *Service) DecideCatalogEntry(ctx context.Context, actor, pkg, action string, req CatalogDecisionRequest) (CatalogDecisionResult, error) {
	var result CatalogDecisionResult
	if strings.TrimSpace(actor) == "" || !catalogPackage.MatchString(pkg) || !req.valid(action) {
		return result, lcErr(http.StatusBadRequest, "catalog_invalid_choice", "Supply the current catalog snapshot and entry details.")
	}
	if s.Catalog == nil {
		return result, catalogDisabledError()
	}
	if _, enabled := s.Catalog.store.policy.reference(); !enabled {
		return result, catalogDisabledError()
	}
	choice := catalogChoice{Package: pkg, Action: action, Seen: catalogMark{Serial: req.Serial, Digest: req.Digest}, Revision: req.Revision, TrustHash: req.TrustHash, AcknowledgePreview: req.AcknowledgePreview}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	event, err := s.Catalog.store.decide(ctx, PortalVersion, actor, choice)
	if err != nil {
		return result, catalogDecisionError(err)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return CatalogDecisionResult{Package: event.Package, Action: event.Action, Serial: event.Serial}, nil
}

// previewGate answers 409 preview_not_acknowledged while the current verified
// catalog lists the package as preview and the caller has not acknowledged it
// (design 7: a stable→preview change keeps the approval; Publish asks). The
// gate needs the catalog itself: no reader (off) has no preview entries.
func (s *Service) previewGate(ctx context.Context, pkg string, acknowledgePreview bool) error {
	if s.Catalog == nil {
		return nil
	}
	if _, enabled := s.Catalog.store.policy.reference(); !enabled {
		return nil
	}
	sel, err := s.Catalog.read(ctx, false)
	if err != nil || sel.document == nil {
		return err
	}
	for _, e := range sel.document.Entries {
		if e.Package == pkg && e.Stability == "preview" {
			if acknowledgePreview {
				return nil
			}
			return lcErr(http.StatusConflict, "preview_not_acknowledged",
				"This entry is preview: runtime acceptance of the image is owed; smoke-test it, then acknowledge to publish")
		}
	}
	return nil
}

func catalogDisabledError() error {
	return lcErr(http.StatusConflict, "catalog_disabled", "Catalog decisions are disabled on this site.")
}

// catalogDecisionError keeps refusal codes fixed: no driver or verification
// text reaches the operator from an unexpected failure (503 with a fixed code).
func catalogDecisionError(err error) error {
	switch code := string(catalogCodeOf(err)); code {
	case "preview_not_acknowledged":
		return lcErr(http.StatusConflict, code, "Acknowledge the preview before approving this entry.")
	case "catalog_snapshot_changed", "catalog_decision_changed", "catalog_entry_changed", "catalog_state_changed", "catalog_entry_missing", "catalog_no_decision", "catalog_invalid_decision":
		return lcErr(http.StatusConflict, code, "The catalog or decision has changed. Reload the catalog and review the entry again.")
	case "catalog_builtin", reasonUnknownFamily, reasonSlugNotInFamily, reasonKubernetesRefused, reasonOSReleaseMismatch, reasonRollingMismatch, reasonDefaultUser, "needs_portal":
		return lcErr(http.StatusConflict, code, "This entry is not eligible for a catalog decision.")
	case "catalog_unavailable", "catalog_revoked_locally", "catalog_downgrade", "catalog_below_floor", "catalog_pin_mismatch", "catalog_equivocation":
		return lcErr(http.StatusConflict, code, "No matching verified catalog is available. Reload the catalog status.")
	default:
		logRefusalCause("catalog_decision_unavailable", err)
		return lcErr(http.StatusServiceUnavailable, "catalog_decision_unavailable", "Could not confirm the decision. Reload the catalog before trying again.")
	}
}

// auditDecision keeps the operator audit event in the same transaction as the
// decision row and its history (design 7: audited with package, trust hash
// and serial).
func (s catalogStore) auditDecision(ctx context.Context, event catalogDecisionEvent, mark catalogMark, revision string) error {
	fields := func(d *catalogDecision) map[string]any {
		if d == nil {
			return nil
		}
		return map[string]any{"status": d.Status, "trustHash": d.TrustHash, "serial": d.Serial, "previewAcknowledged": d.PreviewAcknowledged}
	}
	ev := audit.AdminEvent(event.Actor, event.Actor)
	ev.EventContext = audit.ContextPlatform
	ev.Action = "template_catalog.entry_" + event.Action
	ev.ResourceType = "TEMPLATE_CATALOG_ENTRY"
	ev.ResourceID = event.Package
	ev.ResourceMetadata = map[string]any{"serial": mark.Serial, "digest": mark.Digest, "trustHash": event.TrustHash, "revision": revision}
	ev.Changes = audit.DiffSnapshots(fields(event.Before), fields(event.After))
	ev.Outcome = audit.OutcomeSuccess
	return audit.NewRepo(s.db).Insert(ctx, ev)
}
