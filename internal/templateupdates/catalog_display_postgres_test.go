package templateupdates

// Opt-in REAL PostgreSQL tests (TEMPLATEUPDATES_TEST_POSTGRES): the audit
// event template_catalog.entry_display_changed (design 7). One system event
// per entry whose display_name or deprecated moved in a newly accepted
// catalog while the entry is approved, with the old and new values and the
// catalog serials; written once per change (the event and its baseline in the
// acceptance transaction), never on a read.

import (
	"context"
	"errors"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

const displayAction = "template_catalog.entry_display_changed"

func displayEvents(t *testing.T, s catalogStore) []audit.AuditEvent {
	t.Helper()
	rows, err := audit.NewRepo(s.db).QueryAll(t.Context(), audit.Filter{EventContext: audit.ContextPlatform,
		Action: displayAction, ResourceType: "TEMPLATE_CATALOG_ENTRY", ResourceID: decisionPkg, Operator: true}, 10)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// approveDecision accepts the entry's first catalog and approves it.
func approveDecision(t *testing.T, s catalogStore, raw catalogBytes) {
	t.Helper()
	ctx := t.Context()
	doc, err := s.accept(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	hash := ""
	for _, e := range doc.Entries {
		if e.Package == decisionPkg {
			hash = e.TrustHash
		}
	}
	if hash == "" {
		t.Fatal("entry missing")
	}
	// The decision binds to the active mark the status shows (the document's
	// own serial and digest) and the entry's own trust hash.
	item := decisionItem(t, s, decisionPortal, stateNew)
	if _, err := s.decide(ctx, decisionPortal, "operator", catalogChoice{Seen: item.seen, Package: decisionPkg,
		Action: "approve", TrustHash: hash, AcknowledgePreview: true}); err != nil {
		t.Fatal(err)
	}
}

func TestPGCatalogDisplayChangeAudit(t *testing.T) {
	ctx := t.Context()
	s := decisionFixture(t)
	initial := decisionExample(t, "20261212090000", nil)
	approveDecision(t, s, initial)
	if events := displayEvents(t, s); len(events) != 0 {
		t.Fatalf("events before any display change: %d", len(events))
	}

	// A newer catalog renames the entry and deprecates it: one system event
	// per accepted document, with old and new values and both serials.
	renamed := decisionExample(t, "20261212110000", func(e map[string]any) {
		e["display_name"] = "Debian 14 (retired)"
		e["deprecated"] = map[string]any{"since": "2026-12-12", "reason": "Superseded", "replacement": "proxcloud-vm-debian-15-desktop"}
	})
	if _, err := s.accept(ctx, renamed); err != nil {
		t.Fatal(err)
	}
	events := displayEvents(t, s)
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	ev := events[0]
	if ev.Timestamp == nil {
		t.Fatal("the event has no timestamp")
	}
	if ev.Actor == nil || ev.Actor.Type != audit.ActorSystem || ev.Outcome != audit.OutcomeSuccess ||
		ev.ResourceID != decisionPkg || ev.ResourceDisplayName != "Debian 14 (retired)" {
		t.Fatalf("event shape: %+v", ev)
	}
	if ev.ResourceMetadata["serial"] != "20261212110000" || ev.ResourceMetadata["previousSerial"] != "20261212090000" ||
		ev.ResourceMetadata["package"] != decisionPkg || ev.ResourceMetadata["family"] != "debian" {
		t.Fatalf("metadata: %v", ev.ResourceMetadata)
	}
	fields := map[string]audit.PropertyChange{}
	for _, c := range ev.Changes {
		fields[c.Field] = c
	}
	if len(fields) != 4 || fields["display_name"].OldValue != "Debian 14 desktop" || fields["display_name"].NewValue != "Debian 14 (retired)" ||
		fields["deprecated.since"].NewValue != "2026-12-12" || fields["deprecated.reason"].NewValue != "Superseded" ||
		fields["deprecated.replacement"].NewValue != "proxcloud-vm-debian-15-desktop" {
		t.Fatalf("changes: %+v", ev.Changes)
	}

	// Re-reading serves the event without writing another (not on every read).
	for range 3 {
		if _, _, err := s.lastGood(ctx); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.inventory(ctx, decisionPortal); err != nil {
			t.Fatal(err)
		}
	}
	if events := displayEvents(t, s); len(events) != 1 {
		t.Fatalf("reads wrote events: %d", len(events))
	}

	// A later catalog with the same display fields writes nothing.
	same := decisionExample(t, "20261212120000", func(e map[string]any) {
		e["display_name"] = "Debian 14 (retired)"
		e["deprecated"] = map[string]any{"since": "2026-12-12", "reason": "Superseded", "replacement": "proxcloud-vm-debian-15-desktop"}
	})
	if _, err := s.accept(ctx, same); err != nil {
		t.Fatal(err)
	}
	if events := displayEvents(t, s); len(events) != 1 {
		t.Fatalf("an unchanged display wrote an event: %d", len(events))
	}

	// A different package that was never approved writes nothing either.
	unapproved := decisionExample(t, "20261212130000", func(e map[string]any) {
		e["slug"] = "debian-15-desktop"
		e["package"] = "proxcloud-vm-debian-15-desktop"
		e["display_name"] = "Debian 15 desktop"
		e["os_release"].(map[string]any)["version_id"] = "15"
	})
	if _, err := s.accept(ctx, unapproved); err != nil {
		t.Fatal(err)
	}
	if events := displayEvents(t, s); len(events) != 1 {
		t.Fatalf("an unapproved entry wrote an event: %d", len(events))
	}
}

// TestPGCatalogDisplayRollbackRewritesOnce: a serial reset that re-accepts an
// earlier catalog writes the reverse event; a rollback whose transaction died
// (like the recovery test's) and a re-accept of the same serial never write
// twice — the baseline committed with the event is the record.
func TestPGCatalogDisplayRollbackRewritesOnce(t *testing.T) {
	ctx := t.Context()
	s := decisionFixture(t)
	older := decisionExample(t, "20261212100000", nil)
	approveDecision(t, s, older)
	renamed := decisionExample(t, "20261212110000", func(e map[string]any) { e["display_name"] = "Debian 14 (retired)" })
	if _, err := s.accept(ctx, renamed); err != nil {
		t.Fatal(err)
	}
	if events := displayEvents(t, s); len(events) != 1 {
		t.Fatalf("rename: %d", len(events))
	}
	// A rollback whose transaction died (the recovery test's shape): the
	// state keeps the old mark and the reset writes nothing.
	state, err := s.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	q := catalogRecovery{Highest: state.Highest, ConfirmSerial: state.Highest.Serial,
		TargetDigest: catalogDigest(older.Manifest), Reason: "restore"}
	stop := errors.New("test rollback")
	err = s.db.WithTx(ctx, func(tc context.Context) error {
		if _, err := s.resetSerial(tc, "admin2", q, older, false); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if after, _ := s.read(ctx); after.Highest != state.Highest {
		t.Fatal("the rolled-back reset changed the mark")
	}
	if events := displayEvents(t, s); len(events) != 1 {
		t.Fatalf("a rolled-back reset wrote an event: %d", len(events))
	}
	// The same reset, committed: the reverse event lands.
	if _, err := s.resetSerial(ctx, "admin2", q, older, false); err != nil {
		t.Fatal(err)
	}
	events := displayEvents(t, s)
	if len(events) != 2 {
		t.Fatalf("rollback: %d", len(events))
	}
	var back *audit.AuditEvent
	for i := range events {
		if events[i].ResourceMetadata["serial"] == "20261212100000" && events[i].ResourceMetadata["previousSerial"] == "20261212110000" {
			back = &events[i]
		}
	}
	if back == nil || len(back.Changes) != 1 || back.Changes[0].Field != "display_name" ||
		back.Changes[0].OldValue != "Debian 14 (retired)" || back.Changes[0].NewValue != "Debian 14 desktop" {
		t.Fatalf("reverse event: %+v", back)
	}
}

func displayAccept(t *testing.T, s catalogStore, serial string, mutate func(map[string]any)) {
	t.Helper()
	if _, err := s.accept(t.Context(), decisionExample(t, serial, mutate)); err != nil {
		t.Fatal(err)
	}
}

func displayName(name string) func(map[string]any) {
	return func(e map[string]any) { e["display_name"] = name }
}

// TestPGCatalogDisplayResetToAuditedSerial: a serial reset back to a catalog
// that already produced an event commits (no duplicate-key abort of the
// transaction) and records the move back as its own event.
func TestPGCatalogDisplayResetToAuditedSerial(t *testing.T) {
	ctx := t.Context()
	s := decisionFixture(t)
	approveDecision(t, s, decisionExample(t, "20261212090000", nil))
	target := decisionExample(t, "20261212100000", displayName("Debian 14 B"))
	if _, err := s.accept(ctx, target); err != nil {
		t.Fatal(err)
	}
	displayAccept(t, s, "20261212110000", displayName("Debian 14 C"))
	if events := displayEvents(t, s); len(events) != 2 {
		t.Fatalf("before reset: %d", len(events))
	}
	state, err := s.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	q := catalogRecovery{Highest: state.Highest, ConfirmSerial: state.Highest.Serial,
		TargetDigest: catalogDigest(target.Manifest), Reason: "restore"}
	if _, err := s.resetSerial(ctx, "admin2", q, target, false); err != nil {
		t.Fatalf("reset to an audited serial: %v", err)
	}
	events := displayEvents(t, s)
	if len(events) != 3 {
		t.Fatalf("after reset: %d", len(events))
	}
	found := false
	for _, ev := range events {
		if ev.ResourceMetadata["serial"] == "20261212100000" && ev.ResourceMetadata["previousSerial"] == "20261212110000" {
			found = true
		}
	}
	if !found {
		t.Fatal("no event for the move back")
	}
}

// TestPGCatalogDisplayBaselineEdges: no baseline after an upgrade starts from
// the approval's own values; previousSerial is the last accepted catalog even
// when it changed nothing; an approved entry the new catalog turns changed is
// not audited.
func TestPGCatalogDisplayBaselineEdges(t *testing.T) {
	ctx := t.Context()
	s := decisionFixture(t)
	approveDecision(t, s, decisionExample(t, "20261212090000", nil))
	// The upgrade shape: the baseline table is empty, the approval exists.
	if _, err := s.db.C(catalogDisplayCollection).DeleteMany(ctx, nil); err != nil {
		t.Fatal(err)
	}
	displayAccept(t, s, "20261212100000", nil)
	if events := displayEvents(t, s); len(events) != 0 {
		t.Fatalf("an empty baseline wrote a spurious event: %+v", events)
	}
	displayAccept(t, s, "20261212110000", displayName("Debian 14 B"))
	events := displayEvents(t, s)
	if len(events) != 1 || events[0].ResourceMetadata["previousSerial"] != "20261212100000" {
		t.Fatalf("previousSerial must be the last accepted catalog: %+v", events)
	}
	// A trust-hash move (vcpu) together with a rename: the entry is changed,
	// not approved, under this catalog.
	displayAccept(t, s, "20261212120000", func(e map[string]any) {
		e["display_name"] = "Debian 14 C"
		e["min_resources"].(map[string]any)["vcpu"] = 4
	})
	if events := displayEvents(t, s); len(events) != 1 {
		t.Fatalf("a changed entry was audited: %d", len(events))
	}
}
