package templateupdates

// catalog_decisions.go — the operator approval of signed-catalog entries
// (design section 7). One row per package in the templateCatalogEntry
// collection; a decision is only ever a LOCAL trust statement: it never adds
// an image, never enqueues an import and never carries a digest the operator
// has not seen on the catalog panel.

import (
	"context"
	"sort"
	"strings"
	"time"
)

// The approval rows and the refusal-free history of the decisions. Kept as
// two collections on purpose: a decision row holds the CURRENT decision only,
// the history collection is insert-only and holds every decision an operator
// has ever taken (design 7: who, when, the serial and the trust hash).
const (
	catalogEntryCollection = "templateCatalogEntry"
	catalogDecisionLog     = "templateCatalogEntryHistory"
)

// The states an entry can show (design 7). The stored states are approved
// and rejected only; changed, gone, unsupported, new and builtin are derived
// from the current verified catalog against the stored decision.
const (
	stateBuiltin     = "builtin"
	stateNew         = "new"
	stateApproved    = "approved"
	stateChanged     = "changed"
	stateRejected    = "rejected"
	stateUnsupported = "unsupported"
	stateGone        = "gone"
)

// A decision records the facts seen by the operator. It is never a source of
// images: even the history of a removed package contains no candidate digests.
type catalogDecision struct {
	Package             string              `json:"package"`
	Status              string              `json:"status"`
	TrustHash           string              `json:"trustHash"`
	Serial              string              `json:"serial"`
	Actor               string              `json:"actor"`
	At                  time.Time           `json:"at"`
	Family              string              `json:"family"`
	DisplayName         string              `json:"displayName"`
	Stability           string              `json:"stability"`
	MinPortal           string              `json:"minPortal"`
	Deprecated          *catalogDeprecation `json:"deprecated,omitempty"`
	PreviewAcknowledged bool                `json:"previewAcknowledged"`
}

type catalogDecisionEvent struct {
	Action    string           `json:"action"`
	Actor     string           `json:"actor"`
	At        time.Time        `json:"at"`
	Serial    string           `json:"serial"`
	Package   string           `json:"package"`
	TrustHash string           `json:"trustHash"`
	Before    *catalogDecision `json:"before,omitempty"`
	After     *catalogDecision `json:"after,omitempty"`
}

// The caller supplies the authenticated operator and the snapshot the panel
// displayed (serial + manifest digest). An empty revision means no decision
// yet; a reset keeps the revision so two open dialogs cannot silently
// overwrite one another.
type catalogChoice struct {
	Seen               catalogMark
	Package, Action    string
	TrustHash          string
	Revision           string
	AcknowledgePreview bool
}

type catalogEntryRow struct {
	Package  string           `json:"package"`
	Revision string           `json:"revision"`
	Decision *catalogDecision `json:"decision,omitempty"`
}

// A plan carries its decision row so one locked, re-verified snapshot serves
// the status, discovery and the gate together.
type catalogInventoryItem struct {
	catalogLinePlan
	// seen is the catalog the decision was taken against (the document's own
	// serial and manifest digest, not the high-water mark of a reset or pin).
	seen     catalogMark
	decision *catalogDecision
	revision string
}

// Apply the stored decision to a derived plan (design 7's table). A stored
// rejected stays rejected; an approved entry the catalog still lists is
// approved while its trust hash is unchanged and changed once any trust-hash
// field moved; an approved entry the catalog no longer lists is gone. A
// builtin or unsupported entry ignores the stored decision: an approved entry
// that became needs_portal keeps its approval and is offered again after the
// portal upgrade (the unsupported state shows the reason, not the decision).
func inventoryItem(plan catalogLinePlan, row catalogEntryRow) catalogInventoryItem {
	item := catalogInventoryItem{catalogLinePlan: plan, decision: row.Decision, revision: row.Revision}
	switch {
	case row.Decision == nil || plan.state == stateBuiltin || plan.state == stateUnsupported:
	case plan.state == stateNew && row.Decision.Status == stateRejected:
		plan.state = stateRejected
	case row.Decision.Status == stateApproved:
		if row.Decision.TrustHash == plan.entry.TrustHash {
			plan.state = stateApproved
		} else {
			plan.state = stateChanged
		}
	}
	item.state = plan.state
	return item
}

// inventory derives the entry states of the current verified catalog together
// with the stored decisions, inside one transaction that re-verifies the
// stored bytes (via withLastGood) so a refresh racing this read cannot mix a
// new catalog with old rows.
func (s catalogStore) inventory(ctx context.Context, portal string) ([]catalogInventoryItem, catalogMark, error) {
	var result []catalogInventoryItem
	var active catalogMark
	_, _, err := s.withLastGood(ctx, func(tc context.Context, doc *catalogDocument, mark, _ catalogMark) error {
		active = mark
		var rows []catalogEntryRow
		if err := s.db.C(catalogEntryCollection).Find(tc, nil, &rows); err != nil {
			return err
		}
		byPackage := make(map[string]catalogEntryRow, len(rows))
		for _, row := range rows {
			if !row.valid() {
				return catalogCode("catalog_invalid_decision")
			}
			byPackage[row.Package] = row
		}
		for _, plan := range catalogLinePlans(doc, portal) {
			item := inventoryItem(plan, byPackage[plan.entry.Package])
			item.seen = active
			delete(byPackage, plan.entry.Package)
			result = append(result, item)
		}
		// An approved entry the catalog no longer lists is gone (no new
		// imports; existing templates untouched). Only approvals stay listed:
		// a rejected or never-decided package that leaves the catalog leaves
		// no row a reader could show. A decision-less row (a reset of a gone
		// entry) shows no state and stays unlisted.
		for pkg, row := range byPackage {
			if row.Decision == nil {
				continue
			}
			if row.Decision.Status == stateApproved {
				result = append(result, catalogInventoryItem{seen: active, decision: row.Decision, revision: row.Revision,
					catalogLinePlan: catalogLinePlan{entry: catalogEntry{Package: pkg, Family: row.Decision.Family, DisplayName: row.Decision.DisplayName,
						Stability: row.Decision.Stability, MinPortal: row.Decision.MinPortal}, state: stateGone}})
			}
		}
		return nil
	})
	if err != nil {
		return nil, catalogMark{}, err
	}
	sort.Slice(result, func(i, j int) bool { return result[i].entry.Package < result[j].entry.Package })
	return result, active, nil
}

func (r catalogEntryRow) valid() bool {
	if !catalogPackage.MatchString(r.Package) || r.Revision == "" {
		return false
	}
	d := r.Decision
	if d == nil {
		return true
	}
	if d.Package != r.Package {
		return false
	}
	_, serialOK := catalogStamp(d.Serial)
	return serialOK && d.Package == r.Package && hex64RE.MatchString(d.TrustHash) && strings.TrimSpace(d.Actor) != "" && !d.At.IsZero() &&
		(d.Stability == "preview" || d.Stability == "stable") &&
		(d.Status == stateRejected || d.Status == stateApproved && (d.Stability != "preview" || d.PreviewAcknowledged))
}

// Decide changes only the local decision. The admin adapter enforces
// admin:service:manage and takes the actor from the request context.
func (s catalogStore) decide(ctx context.Context, portal, actor string, choice catalogChoice) (*catalogDecisionEvent, error) {
	if strings.TrimSpace(actor) == "" || !catalogPackage.MatchString(choice.Package) {
		return nil, catalogCode("catalog_invalid_choice")
	}
	var event catalogDecisionEvent
	_, _, err := s.withLastGood(ctx, func(tc context.Context, doc *catalogDocument, active, _ catalogMark) error {
		pkg := choice.Package
		if _, builtin := builtinCatalogEntries()[pkg]; builtin {
			return catalogCode("catalog_builtin")
		}
		table := s.db.C(catalogEntryCollection)
		var row catalogEntryRow
		found, err := table.Get(tc, pkg, &row)
		if err != nil {
			return err
		}
		if found && !row.valid() {
			return catalogCode("catalog_invalid_decision")
		}
		// Bind each new decision to the exact catalog the panel displayed; a
		// refresh that landed meanwhile must not decide on stale facts.
		if choice.Seen != active {
			return catalogCode("catalog_snapshot_changed")
		}
		if row.Revision != choice.Revision {
			return catalogCode("catalog_decision_changed")
		}
		event = catalogDecisionEvent{Package: pkg, Serial: doc.Serial, Actor: actor, At: time.Now().UTC(), Before: row.Decision, Action: choice.Action}
		switch choice.Action {
		case "reset":
			if row.Decision == nil {
				return catalogCode("catalog_no_decision")
			}
			event.TrustHash = row.Decision.TrustHash
		case "approve", "reject":
			var entry *catalogEntry
			for i := range doc.Entries {
				if doc.Entries[i].Package == pkg {
					entry = &doc.Entries[i]
					break
				}
			}
			if entry == nil {
				return catalogCode("catalog_entry_missing")
			}
			if reason := entry.unsupportedReason(portal); reason != "" {
				return catalogCode(reason)
			}
			if choice.TrustHash != entry.TrustHash {
				return catalogCode("catalog_entry_changed")
			}
			status := stateRejected
			if choice.Action == "approve" {
				if entry.Stability == "preview" && !choice.AcknowledgePreview {
					return catalogCode("preview_not_acknowledged")
				}
				status = stateApproved
			}
			event.TrustHash = entry.TrustHash
			event.After = &catalogDecision{
				Package: pkg, Status: status, TrustHash: entry.TrustHash, Serial: doc.Serial, Actor: actor, At: event.At,
				Family: entry.Family, DisplayName: entry.DisplayName, Stability: entry.Stability, MinPortal: entry.MinPortal, Deprecated: entry.Deprecated,
				PreviewAcknowledged: status == stateApproved && entry.Stability == "preview",
			}
		default:
			return catalogCode("catalog_invalid_choice")
		}
		revision, err := s.db.C(catalogDecisionLog).InsertOne(tc, event)
		if err != nil {
			return err
		}
		if err := table.Upsert(tc, pkg, catalogEntryRow{Package: pkg, Revision: revision, Decision: event.After}); err != nil {
			return err
		}
		return s.auditDecision(tc, event, active, revision)
	})
	if err != nil {
		return nil, err
	}
	return &event, nil
}
