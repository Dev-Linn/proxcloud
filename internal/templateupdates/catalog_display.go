package templateupdates

// catalog_display.go — the display fields of the catalog (design 7: the
// fields outside the trust hash that change without re-approval) and their
// audit. When a newly accepted catalog moves the display_name or the
// deprecated of an entry that is approved, one system audit event per entry
// records the old and new values and the catalog serials. The event is
// written in the same transaction as the acceptance (under catalogLock)
// together with the new baseline: a re-accept of the same catalog writes
// nothing again, and neither does a read.

import (
	"context"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

const (
	catalogDisplayCollection = "templateCatalogDisplay"
	catalogDisplayAction     = "template_catalog.entry_display_changed"
)

// The baseline of what the last accepted catalog said about an entry's
// display fields: presentation only, never identity, approval or images.
type catalogDisplayBaseline struct {
	Package    string              `json:"package"`
	Name       string              `json:"name"`
	Deprecated *catalogDeprecation `json:"deprecated,omitempty"`
	Serial     string              `json:"serial"`
	Family     string              `json:"family"`
}

func (d catalogDisplayBaseline) fields() map[string]any {
	m := map[string]any{"display_name": d.Name}
	if dep := d.Deprecated; dep != nil {
		m["deprecated.since"] = dep.Since
		m["deprecated.reason"] = dep.Reason
		if dep.Replacement != "" {
			m["deprecated.replacement"] = dep.Replacement
		}
	}
	return m
}

// saveCatalog writes an accepted catalog: the display-change audit events,
// the display baselines and the state row in ONE transaction (the caller
// holds catalogLock), so an event and the baseline it moves commit or roll
// back together: a re-accept of the same serial finds its baseline and writes
// nothing, and a rolled-back acceptance leaves nothing to skip. The audit
// follows the derived state (inventoryItem): only an entry that stays
// approved under this catalog is audited. An approved entry without a
// baseline (the first acceptance after an upgrade) starts from the values
// its approval recorded.
func (s catalogStore) saveCatalog(tc context.Context, state catalogState, raw catalogBytes, doc *catalogDocument) error {
	var prior []catalogDisplayBaseline
	if err := s.db.C(catalogDisplayCollection).Find(tc, nil, &prior); err != nil {
		return err
	}
	byPackage := make(map[string]catalogDisplayBaseline, len(prior))
	for _, d := range prior {
		byPackage[d.Package] = d
	}
	var rows []catalogEntryRow
	if err := s.db.C(catalogEntryCollection).Find(tc, nil, &rows); err != nil {
		return err
	}
	decisions := make(map[string]catalogEntryRow, len(rows))
	for _, row := range rows {
		decisions[row.Package] = row
	}
	listed := make(map[string]bool, len(doc.Entries))
	for _, entry := range doc.Entries {
		listed[entry.Package] = true
	}
	repo := audit.NewRepo(s.db)
	for _, plan := range catalogLinePlans(doc, PortalVersion) {
		entry := plan.entry
		if !listed[entry.Package] {
			continue // a builtin line the catalog does not list
		}
		new := catalogDisplayBaseline{Package: entry.Package, Name: entry.DisplayName, Deprecated: entry.Deprecated,
			Serial: doc.Serial, Family: entry.Family}
		old, seen := byPackage[entry.Package]
		if seen && old.Serial == doc.Serial {
			continue // this catalog was audited already
		}
		byPackage[entry.Package] = new
		row := decisions[entry.Package]
		if inventoryItem(plan, row).state != stateApproved {
			// Not approved under this catalog (waiting, rejected, changed,
			// unsupported): nothing to audit, the baseline still follows.
			continue
		}
		if !seen {
			d := row.Decision
			old = catalogDisplayBaseline{Package: entry.Package, Name: d.DisplayName, Deprecated: d.Deprecated, Serial: d.Serial, Family: d.Family}
		}
		changes := audit.DiffSnapshots(old.fields(), new.fields())
		if len(changes) == 0 {
			continue
		}
		ev := audit.SystemEvent()
		ev.EventContext = audit.ContextPlatform
		ev.Action = catalogDisplayAction
		ev.ResourceType = "TEMPLATE_CATALOG_ENTRY"
		ev.ResourceID = entry.Package
		ev.ResourceDisplayName = entry.DisplayName
		ev.ResourceMetadata = map[string]any{"package": entry.Package, "family": entry.Family, "previousSerial": old.Serial, "serial": doc.Serial}
		ev.Changes = changes
		ev.Outcome = audit.OutcomeSuccess
		if err := repo.Insert(tc, ev); err != nil {
			return err
		}
	}
	for pkg, d := range byPackage {
		if !listed[pkg] {
			continue // keep the baseline of a package the catalog no longer lists
		}
		if err := s.db.C(catalogDisplayCollection).Upsert(tc, d.Package, d); err != nil {
			return err
		}
	}
	return s.db.C(catalogCollection).Upsert(tc, catalogRow, state)
}
