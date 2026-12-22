package templateupdates

// Opt-in REAL PostgreSQL tests (TEMPLATEUPDATES_TEST_POSTGRES, like the rest
// of *_postgres_test.go): the approval lifecycle of one catalog entry on real
// transactions — every state transition of design 7, the audit rows, the
// import gate and the preview-publish gate, and the serial reset.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

const (
	decisionPkg    = "proxcloud-vm-debian-14-desktop"
	decisionPortal = "0.15.2-dev"
)

func decisionFixture(t *testing.T) catalogStore {
	t.Helper()
	db, _ := pgFixture(t)
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.C("auditEvent").Ensure(t.Context()); err != nil { // the decision audits in its transaction
		t.Fatal(err)
	}
	return s
}

// PreviewPublishHTTPFixture exposes the offline catalog fixture to the external
// test package, which can mount the admin routes without an import cycle.
func PreviewPublishHTTPFixture(t *testing.T) (*Service, string) {
	t.Helper()
	s := decisionFixture(t)
	if _, err := s.accept(t.Context(), decisionExample(t, "20261212090000", nil)); err != nil {
		t.Fatal(err)
	}
	smokes := PGSmokes{DB: s.db}
	if err := smokes.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	return &Service{DB: s.db, Receipts: PGReceipts{DB: s.db}, Smokes: smokes, VMEnabled: true, Catalog: noCatalogFetch(s)}, decisionPkg
}

// decisionExample takes the fixture's second entry (debian-13-desktop) and
// turns it into a catalog-only entry the portal does not compile in.
func decisionExample(t *testing.T, serial string, edit func(map[string]any)) catalogBytes {
	t.Helper()
	raw, _ := catalogExample(t, serial)
	raw.Document = mutate(t, raw.Document, func(m map[string]any) {
		entry := m["entries"].([]any)[1].(map[string]any)
		entry["slug"] = "debian-14-desktop"
		entry["package"] = decisionPkg
		entry["display_name"] = "Debian 14 desktop"
		entry["os_release"].(map[string]any)["version_id"] = "14"
		if edit != nil {
			edit(entry)
		}
	})
	raw.Manifest = []byte(fmt.Sprintf("fixture:%x", sha256.Sum256(raw.Document)))
	return raw
}

func decisionItem(t *testing.T, s catalogStore, portal, want string) catalogInventoryItem {
	t.Helper()
	rows, _, err := s.inventory(t.Context(), portal)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.entry.Package == decisionPkg {
			if row.state != want {
				t.Fatalf("got state %s want %s", row.state, want)
			}
			return row
		}
	}
	t.Fatal("decision row missing")
	return catalogInventoryItem{}
}

func decisionLog(t *testing.T, s catalogStore, n int) []catalogDecisionEvent {
	t.Helper()
	var events []catalogDecisionEvent
	if err := s.db.C(catalogDecisionLog).Find(t.Context(), nil, &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != n {
		t.Fatalf("history length %d want %d", len(events), n)
	}
	return events
}

func decisionAudit(t *testing.T, s catalogStore, action string) []audit.AuditEvent {
	t.Helper()
	rows, err := audit.NewRepo(s.db).QueryAll(t.Context(), audit.Filter{EventContext: audit.ContextPlatform,
		Action: "template_catalog.entry_" + action, ResourceType: "TEMPLATE_CATALOG_ENTRY", ResourceID: decisionPkg, Operator: true}, 10)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestPGCatalogDecisionLifecycle(t *testing.T) {
	ctx := t.Context()
	s := decisionFixture(t)
	accept := func(serial string, edit func(map[string]any)) {
		t.Helper()
		if _, err := s.accept(ctx, decisionExample(t, serial, edit)); err != nil {
			t.Fatal(err)
		}
	}
	accept("20261212090000", nil)
	first := decisionItem(t, s, decisionPortal, stateNew)
	choice := catalogChoice{Seen: first.seen, Package: decisionPkg, TrustHash: first.entry.TrustHash, Action: "approve"}
	if _, err := s.decide(ctx, decisionPortal, "admin1", choice); err == nil || err.Error() != "preview_not_acknowledged" {
		t.Fatal(err)
	}
	decisionLog(t, s, 0)
	choice.AcknowledgePreview = true
	if _, err := s.decide(ctx, decisionPortal, "admin1", choice); err != nil {
		t.Fatal(err)
	}
	row := decisionItem(t, s, decisionPortal, stateApproved)
	if row.revision == "" || row.decision == nil || row.decision.Actor != "admin1" || row.decision.Serial != "20261212090000" || !row.decision.PreviewAcknowledged ||
		row.decision.Deprecated == nil || row.decision.Deprecated.Reason != "Example only" || row.decision.DisplayName != "Debian 14 desktop" {
		t.Fatal(row)
	}
	// A fresh reader without a registry response can only recover this decision from persistence.
	reloaded := &CatalogReader{store: s, now: time.Now, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
		return catalogBytes{}, catalogCode("catalog_unreachable")
	})}
	status, err := reloaded.CatalogStatus(ctx, false)
	if err != nil || status.Source != "last_good" || status.Digest != first.seen.Digest {
		t.Fatalf("reloaded catalog: %+v %v", status, err)
	}
	var approvedEntry CatalogEntry
	for _, entry := range status.Entries {
		if entry.Package == decisionPkg {
			approvedEntry = entry
		}
	}
	if approvedEntry.State != stateApproved || approvedEntry.Revision != row.revision || approvedEntry.TrustHash != choice.TrustHash ||
		approvedEntry.ApprovedBy != row.decision.Actor || approvedEntry.ApprovedAt != row.decision.At.UTC().Format(time.RFC3339) {
		t.Fatalf("reloaded approval: %+v", approvedEntry)
	}
	event := decisionLog(t, s, 1)[0]
	if event.Before != nil || event.After == nil || event.After.TrustHash != choice.TrustHash || event.Action != "approve" {
		t.Fatal(event)
	}
	if rows := decisionAudit(t, s, "approve"); len(rows) != 1 || rows[0].Actor == nil || rows[0].Actor.ID != "admin1" ||
		rows[0].ResourceMetadata["trustHash"] != choice.TrustHash || rows[0].ResourceMetadata["serial"] != "20261212090000" {
		t.Fatal(rows)
	}
	// Display fields move without re-approval: rename, deprecation gone,
	// preview -> stable (no new acknowledgement).
	accept("20261212100000", func(e map[string]any) {
		e["display_name"] = "Renamed"
		e["deprecated"] = nil
		e["stability"] = "stable"
		e["min_portal"] = "0.15.3"
	})
	approved := decisionItem(t, s, decisionPortal, stateUnsupported) // the higher min_portal gates this portal
	if approved.reason != "needs_portal" || approved.revision != row.revision {
		t.Fatal(approved)
	}
	if newer := decisionItem(t, s, "0.15.3", stateApproved); newer.entry.DisplayName != "Renamed" || newer.decision.Stability != "preview" {
		t.Fatal(newer)
	}
	// A trust-hash field moves: changed until approved again.
	accept("20261212110000", func(e map[string]any) { e["min_resources"].(map[string]any)["vcpu"] = 4 })
	changed := decisionItem(t, s, decisionPortal, stateChanged)
	choice.Seen, choice.Revision = changed.seen, changed.revision
	if _, err := s.decide(ctx, decisionPortal, "admin2", choice); err == nil || err.Error() != "catalog_entry_changed" {
		t.Fatal(err)
	}
	choice.TrustHash = changed.entry.TrustHash
	if _, err := s.decide(ctx, decisionPortal, "admin2", choice); err != nil {
		t.Fatal(err)
	}
	decisionItem(t, s, decisionPortal, stateApproved)
	// The entry leaves the catalog: gone (no new imports; row kept for the reset).
	gone, _ := catalogExample(t, "20261212120000")
	if _, err := s.accept(ctx, gone); err != nil {
		t.Fatal(err)
	}
	removed := decisionItem(t, s, decisionPortal, stateGone)
	if removed.entry.Family != "debian" || len(removed.entry.Images) != 0 {
		t.Fatal(removed)
	}
	choice.Seen, choice.Revision = removed.seen, removed.revision
	if _, err := s.decide(ctx, decisionPortal, "admin2", choice); err == nil || err.Error() != "catalog_entry_missing" {
		t.Fatal(err)
	}
	choice.Action = "reset"
	reset, err := s.decide(ctx, decisionPortal, "admin2", choice)
	if err != nil || reset.Before == nil || reset.After != nil || reset.TrustHash != changed.entry.TrustHash {
		t.Fatal(reset, err)
	}
	if rows := decisionAudit(t, s, "reset"); len(rows) != 1 {
		t.Fatal(rows)
	}
	// The reset kept the row with no decision while the entry is still gone:
	// every inventory-derived read (the status, the discovery, the gate) must
	// read it without panicking on the empty decision; a decision-less row of
	// a gone entry simply stays unlisted. The reset is decision 3; the final
	// reject makes 4.
	if _, _, err := s.inventory(ctx, decisionPortal); err != nil {
		t.Fatal(err)
	}
	// Back in the catalog: new again, and a reject needs the current revision.
	accept("20261212130000", nil)
	fresh := decisionItem(t, s, decisionPortal, stateNew)
	if fresh.revision == "" || fresh.revision == row.revision {
		t.Fatal(fresh)
	}
	choice = catalogChoice{Seen: fresh.seen, Package: decisionPkg, Action: "reject", TrustHash: fresh.entry.TrustHash}
	if _, err := s.decide(ctx, decisionPortal, "admin1", choice); err == nil || err.Error() != "catalog_decision_changed" {
		t.Fatal(err)
	}
	choice.Revision = fresh.revision
	if _, err := s.decide(ctx, decisionPortal, "admin1", choice); err != nil {
		t.Fatal(err)
	}
	decisionItem(t, s, decisionPortal, stateRejected)
	if len(decisionLog(t, s, 4)) != 4 {
		t.Fatal("history")
	}
	if a := decisionAudit(t, s, "reject"); len(a) != 1 {
		t.Fatal(a)
	}
}

func TestPGCatalogDecisionRefusals(t *testing.T) {
	s := decisionFixture(t)
	ctx := t.Context()
	doc, err := s.accept(ctx, decisionExample(t, "20261212090000", nil))
	if err != nil {
		t.Fatal(err)
	}
	choice := catalogChoice{Seen: decisionItem(t, s, decisionPortal, stateNew).seen, Package: decisionPkg,
		Action: "approve", TrustHash: doc.Entries[1].TrustHash, AcknowledgePreview: true}
	for _, tc := range []struct{ pkg, actor, portal, want string }{
		{decisionPkg, " ", decisionPortal, "catalog_invalid_choice"},
		{decisionPkg, "operator", "0.15.1", "needs_portal"},
		{"proxcloud-vm-cachyos", "operator", decisionPortal, "catalog_builtin"},
		{"proxcloud-vm-fedora-41", "operator", decisionPortal, "catalog_entry_missing"},
	} {
		choice.Package = tc.pkg
		if _, err := s.decide(ctx, tc.portal, tc.actor, choice); err == nil || err.Error() != tc.want {
			t.Fatalf("%s: %v", tc.want, err)
		}
	}
	choice.Package = decisionPkg
	// A stale dialog (an older serial) and a decision over changed facts.
	stale := choice
	stale.Seen = catalogMark{Serial: "20261212085959", Digest: stale.Seen.Digest}
	if _, err := s.decide(ctx, decisionPortal, "operator", stale); err == nil || err.Error() != "catalog_snapshot_changed" {
		t.Fatal(err)
	}
	decisionLog(t, s, 0)
	// The audit insert fails: the decision row and the history roll back too.
	if _, err := s.db.Pool.Exec(ctx, `ALTER TABLE "auditEvent" ADD CONSTRAINT reject_fixture_event CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.decide(ctx, decisionPortal, "operator", choice); err == nil {
		t.Fatal("the decision committed without its audit event")
	}
	decisionLog(t, s, 0)
	decisionItem(t, s, decisionPortal, stateNew)
}

func TestPGCatalogDecisionConcurrent(t *testing.T) {
	s := decisionFixture(t)
	ctx := t.Context()
	doc, err := s.accept(ctx, decisionExample(t, "20261212090000", nil))
	if err != nil {
		t.Fatal(err)
	}
	seen := decisionItem(t, s, decisionPortal, stateNew).seen
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, action := range []string{"approve", "reject"} {
		go func() {
			<-start
			_, err := s.decide(ctx, decisionPortal, "operator", catalogChoice{Seen: seen, Package: decisionPkg, TrustHash: doc.Entries[1].TrustHash, Action: action, AcknowledgePreview: true})
			done <- err
		}()
	}
	close(start)
	success, conflict := 0, 0
	for range 2 {
		err := <-done
		if err == nil {
			success++
		} else if err.Error() == "catalog_decision_changed" {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
}

func TestPGCatalogGateAndPreviewPublish(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := t.Context()
	smokes := PGSmokes{DB: db}
	if err := smokes.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	svc, req := pgService(t, db, jobs) // the fake registry holds the golden debian-13 artifact
	svc.Smokes = smokes
	const slug = "debian-14-desktop"
	raw, sums, disk := golden(t, "os")
	diskSHA := fmt.Sprintf("%x", sha256.Sum256(disk))
	manifestSHA := fmt.Sprintf("%x", sha256.Sum256(raw))
	outer := artifactManifest(raw, sums, disk, false)
	// The fixture's own listed digest: the registry does NOT hold it, so the
	// import of an approved catalog-only entry passes the gate and fails its
	// contract cross-check here (the golden artifact binds to debian-13) —
	// exactly what this test asserts: the gate let it through.
	listedDigest := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	listed := &catalogLineRegistry{}
	listed.add(req.Package, req.Digest, "2026-11-11T01:00:00Z", "debian-13-os-20261111000000-aaaaaaaaaaaa", outer, raw, sums)
	svc.SetRegistryFactory(func(string) (Registry, error) { return listed, nil })
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	catalogRaw := decisionExample(t, "20261212090000", func(e map[string]any) {
		e["min_resources"] = map[string]any{"vcpu": 4, "memory_mib": 4096, "disk_gib": 20}
		e["images"] = []any{map[string]any{
			"tag": ImageTagFor(slug, "os", "", "20261111000000", strings.Repeat("a", 40)), "build_version": "20261111000000", "digest": listedDigest,
			"source_commit": strings.Repeat("a", 40), "run_ref": catalogRepoURL + "/actions/runs/123",
			"disk_bytes": len(disk), "virtual_size_bytes": 20 << 30, "disk_sha256": diskSHA, "manifest_sha256": manifestSHA,
		}}
	})
	doc, err := s.accept(ctx, catalogRaw)
	if err != nil {
		t.Fatal(err)
	}
	svc.Catalog = &CatalogReader{store: s, now: time.Now,
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return catalogBytes{}, errors.New("no fetch in this test")
		})}
	code := func(err error) string {
		var le *LifecycleError
		if errors.As(err, &le) {
			return le.Code
		}
		return ""
	}
	// The compiled-in package passes the gate (state builtin) even though the
	// catalog lists only the debian-14 entry: the legacy listing applies and
	// the import runs as before (the receipt commits; no job runs here).
	rec, err := svc.EnqueueVM(ctx, req, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Payload.Package != req.Package || rec.Payload.OS != "debian-13" {
		t.Fatal(rec.Payload)
	}
	// The catalog-only package in state new: refused with the fixed code
	// before any registry read.
	offered := req
	offered.Package = decisionPkg
	offered.Digest = listedDigest
	offered.ConfirmDigest = listedDigest
	listed.reads = nil
	if _, err := svc.EnqueueVM(ctx, offered, "admin"); code(err) != "catalog_entry_not_approved" || len(listed.reads) != 0 {
		t.Fatalf("gate: %v reads=%v", err, listed.reads)
	}
	// Approve. An unlisted digest is then refused with the fixed code (still
	// before any registry read); the listed one passes the gate into the
	// import path, which fails its own verification here.
	if _, err := s.decide(ctx, decisionPortal, "operator", catalogChoice{Seen: decisionItem(t, s, decisionPortal, stateNew).seen,
		Package: decisionPkg, Action: "approve", TrustHash: doc.Entries[1].TrustHash, AcknowledgePreview: true}); err != nil {
		t.Fatal(err)
	}
	if state := decisionItem(t, s, decisionPortal, stateApproved).state; state != stateApproved {
		t.Fatal(state)
	}
	missing := offered
	missing.Digest = dg('f')
	missing.ConfirmDigest = missing.Digest
	if _, err := svc.EnqueueVM(ctx, missing, "admin"); code(err) != "catalog_image_missing" {
		t.Fatalf("missing: %v", err)
	}
	// The gate lets the listed digest through; the import path then refuses
	// it on its own terms (the registry does not hold it here).
	if _, err := svc.EnqueueVM(ctx, offered, "admin"); err == nil {
		t.Fatal("the import path accepted an artifact the registry does not hold")
	}
	if len(listed.reads) != 0 {
		t.Fatal("the gate read the registry for a digest the catalog does not offer")
	}
	// The preview gate at Publish: while the current catalog lists the entry
	// as preview, Publish without the acknowledgement refuses.
	if _, err := s.accept(ctx, decisionExample(t, "20261212100000", func(e map[string]any) { e["stability"] = "preview" })); err != nil {
		t.Fatal(err)
	}
	var le *LifecycleError
	if err := svc.previewGate(ctx, decisionPkg, false); !errors.As(err, &le) || le.Code != "preview_not_acknowledged" {
		t.Fatal(err)
	}
	if err := svc.previewGate(ctx, decisionPkg, true); err != nil {
		t.Fatal(err)
	}
	// An advance must pass the operator's acknowledgement to the preview gate.
	// With no target nodes, a confirmed advance has nothing to change.
	advance := PublishAllInput{ServiceID: req.ServiceID, Package: decisionPkg, Digest: listedDigest, ConfirmDigest: listedDigest}
	provider := newSmokePVE()
	if _, err := svc.PublishAll(ctx, lifecycleFake{provider}, advance, "operator", true); code(err) != "preview_not_acknowledged" {
		t.Fatalf("advance without preview acknowledgement: %v", err)
	}
	advance.AcknowledgePreview = true
	report, err := svc.PublishAll(ctx, lifecycleFake{provider}, advance, "operator", true)
	if err != nil || report.Error != nil || len(report.Actions) != 0 || provider.mutations != 0 {
		t.Fatalf("acknowledged advance: report %+v, error %v, mutations %d", report, err, provider.mutations)
	}

	t.Run("acknowledgement reaches ready node", func(t *testing.T) {
		// Only the fake provider gets a template; the receipts stand in for an import and a passing smoke test.
		payload := rec.Payload
		payload.Package, payload.OS, payload.Digest = decisionPkg, slug, listedDigest
		payload.Tag = ImageTagFor(slug, "os", "", payload.BuildVersion, strings.Repeat("a", 40))
		f := &publishAllFixture{t: t, s: svc, pv: newSmokePVE(), p: payload}
		const vmid = 9210
		id := f.imported(req.Node, vmid, false)
		f.smoked(id, req.Node, vmid, SmokePass, "")
		advance.Nodes = []pve.Node{{Node: req.Node, Status: "online"}}

		report, err := svc.PublishAll(t.Context(), lifecycleFake{f.pv}, advance, "operator", true)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Nodes) != 1 || report.Nodes[0].VMID != vmid || report.Nodes[0].State != NodePublished {
			t.Fatalf("acknowledged ready node was not published: %+v", report.Nodes)
		}
		if f.pv.mutations != 1 || !isPublished(f.pv.vms[vmid].cfg.Str("tags"), payload.Variant) {
			t.Fatalf("expected one publish tag write on the fake node, got %v", f.pv.calls)
		}
	})
	// A package the catalog does not list has no preview entry to acknowledge,
	// and with no reader (off) the gate is inert.
	if err := svc.previewGate(ctx, "proxcloud-vm-debian-13", false); err != nil {
		t.Fatal(err)
	}
	if err := (&Service{}).previewGate(ctx, decisionPkg, false); err != nil {
		t.Fatal(err)
	}
}

// An approved catalog-only entry is offered as a VM line in discovery (the
// store-backed branch of catalogSelection.discoverVM) and its listed digest
// enqueues with the entry's minimum resources on the payload; a package in
// state new is refused 409 catalog_entry_not_approved and is not offered.
func TestPGCatalogApprovedEntryDiscoveryAndImport(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := t.Context()
	svc, _ := pgService(t, db, jobs) // the fake registry is replaced below
	const slug = "debian-14-desktop"
	raw, sums, disk := golden14Desktop(t)
	diskSHA := fmt.Sprintf("%x", sha256.Sum256(disk))
	manifestSHA := fmt.Sprintf("%x", sha256.Sum256(raw))
	tag := ImageTagFor(slug, "os", "", "20261111000000", strings.Repeat("a", 40))
	outer := artifactManifest(raw, sums, disk, false)
	oci, err := json.Marshal(outer)
	if err != nil {
		t.Fatal(err)
	}
	digest := catalogDigest(oci)
	reg := &catalogLineRegistry{}
	reg.add("proxcloud-vm-"+slug, digest, "2026-11-11T01:00:00Z", tag, outer, raw, sums)
	svc.SetRegistryFactory(func(string) (Registry, error) { return reg, nil })
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	catalogRaw := decisionExample(t, "20261212090000", func(e map[string]any) {
		e["min_resources"] = map[string]any{"vcpu": 4, "memory_mib": 4096, "disk_gib": 20}
		e["images"] = []any{map[string]any{
			"tag": tag, "build_version": "20261111000000", "digest": digest,
			"source_commit": strings.Repeat("a", 40), "run_ref": catalogRepoURL + "/actions/runs/123",
			"disk_bytes": len(disk), "virtual_size_bytes": 20 << 30, "disk_sha256": diskSHA, "manifest_sha256": manifestSHA,
		}}
	})
	doc, err := s.accept(ctx, catalogRaw)
	if err != nil {
		t.Fatal(err)
	}
	svc.Catalog = &CatalogReader{store: s, now: time.Now,
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return catalogBytes{}, errors.New("no fetch in this test")
		})}
	// The mark decisions bind to: the document's own serial + digest.
	seen := catalogMark{Serial: "20261212090000", Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(catalogRaw.Manifest))}
	sel, err := svc.Catalog.read(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	// Not approved yet: no line of the catalog-only entry is offered (the
	// fixture's built-in entries are still offered, their digests are not in
	// this registry).
	lines, err := sel.discoverVM(ctx, reg, decisionPortal)
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range lines {
		if ln.Package == decisionPkg {
			t.Fatalf("unapproved entry offered: %+v", ln)
		}
	}
	offered := VMRequest{Package: decisionPkg, Digest: digest, ConfirmDigest: digest, ServiceID: strings.Repeat("svc", 40),
		Node: "pve1", ImportStorage: "nas-import", DiskStorage: "local-zfs"}
	var le *LifecycleError
	if _, err := svc.EnqueueVM(ctx, offered, "admin"); !errors.As(err, &le) || le.Code != "catalog_entry_not_approved" {
		t.Fatalf("unapproved enqueue: %v", err)
	}
	// Approve.
	if _, err := s.decide(ctx, decisionPortal, "operator", catalogChoice{Seen: seen, Package: decisionPkg,
		Action: "approve", TrustHash: doc.Entries[1].TrustHash, AcknowledgePreview: true}); err != nil {
		t.Fatal(err)
	}
	// The store-backed branch offers the approved entry as a VM line.
	lines, err = sel.discoverVM(ctx, reg, decisionPortal)
	if err != nil {
		t.Fatal(err)
	}
	var found *VMLine
	for i := range lines {
		if lines[i].Package == decisionPkg {
			found = &lines[i]
		}
	}
	if found == nil || found.Line != slug+"/os" || found.OS != slug ||
		found.CatalogFamily != "debian" || found.CatalogDisplayName != "Debian 14 desktop" || found.Latest == nil || found.Latest.Digest != digest {
		t.Fatalf("approved entry not offered: %+v", found)
	}
	// Enqueue accepts the validly labelled artifact and carries the entry's
	// minimum resources onto the job payload.
	rec, err := svc.EnqueueVM(ctx, offered, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Payload.OS != slug || rec.Payload.Package != decisionPkg || rec.Payload.MinVCPU != 4 || rec.Payload.MinMemoryMiB != 4096 {
		t.Fatalf("payload: %+v", rec.Payload)
	}
	// The built-in import keeps the family default (no minimum on the payload):
	// serve the pgService golden under its own package too.
	raw13, sums13, disk13 := golden(t, "os")
	outer13 := artifactManifest(raw13, sums13, disk13, false)
	reg.add("proxcloud-vm-debian-13", dg('1'), "2026-11-11T01:00:00Z", "debian-13-os-20261111000000-aaaaaaaaaaaa", outer13, raw13, sums13)
	builtin, err := svc.EnqueueVM(ctx, VMRequest{Package: "proxcloud-vm-debian-13", Digest: dg('1'), ConfirmDigest: dg('1'),
		ServiceID: strings.Repeat("svc", 40), Node: "pve1", ImportStorage: "nas-import", DiskStorage: "local-zfs"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if builtin.Payload.MinVCPU != 0 || builtin.Payload.MinMemoryMiB != 0 {
		t.Fatalf("builtin payload carries a minimum: %+v", builtin.Payload)
	}
}

func TestPGCatalogRecovery(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	target, _ := catalogExample(t, "20261212090000")
	current, currentMark := catalogExample(t, "20261212110000")
	// A site whose last good is the bad catalog: the target passed first.
	if _, err := s.accept(ctx, target); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, current); err != nil {
		t.Fatal(err)
	}
	q := catalogRecovery{Highest: currentMark, ConfirmSerial: "20261212110000",
		TargetDigest: fmt.Sprintf("sha256:%x", sha256.Sum256(target.Manifest)), Reason: " restore the verified snapshot "}
	event, err := s.resetSerial(ctx, "operator", q, target, false)
	if err != nil {
		t.Fatal(err)
	}
	if event.Before.Serial != "20261212110000" || event.After.Serial != "20261212090000" || event.Reason != "restore the verified snapshot" {
		t.Fatal(event)
	}
	state, err := s.read(ctx)
	if err != nil || state.Highest != event.After || state.LastGood == nil {
		t.Fatal(state, err)
	}
	// The retired digest is refused from the pointer, a pin and a mirror.
	if _, err := s.accept(ctx, current); err == nil || err.Error() != "catalog_revoked_locally" {
		t.Fatal(err)
	}
	var revoked catalogRecoveryEvent
	if ok, err := s.db.C(catalogRevokedCollection).Get(ctx, event.Before.Digest, &revoked); err != nil || !ok {
		t.Fatal(ok, err)
	}
	rows, err := audit.NewRepo(s.db).QueryAll(ctx, audit.Filter{EventContext: audit.ContextPlatform, Action: "template_catalog.serial_reset",
		ResourceType: "TEMPLATE_CATALOG", ResourceID: catalogRow, Operator: true}, 10)
	if err != nil || len(rows) != 1 || rows[0].ResourceMetadata["reason"] != "restore the verified snapshot" ||
		rows[0].ResourceMetadata["revokedDigest"] != event.Before.Digest {
		t.Fatal(err, rows)
	}
	// A refresh after the reset takes any newer good catalog again (the
	// retired current digest is gone from the accepted chain for good).
	newer, mark := catalogExample(t, "20261212130000")
	if _, err := s.accept(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if doc, _, err := s.lastGood(ctx); err != nil || doc.Serial != mark.Serial {
		t.Fatal(err)
	}
}

func TestPGCatalogRecoveryRollbackAndRace(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	target, _ := catalogExample(t, "20261212090000")
	current, mark := catalogExample(t, "20261212110000")
	if _, err := s.accept(ctx, current); err != nil {
		t.Fatal(err)
	}
	q := catalogRecovery{Highest: mark, ConfirmSerial: mark.Serial,
		TargetDigest: fmt.Sprintf("sha256:%x", sha256.Sum256(target.Manifest)), Reason: "restore"}
	stop := errors.New("rollback fixture")
	err := s.db.WithTx(ctx, func(tc context.Context) error {
		if _, err := s.resetSerial(tc, "operator", q, target, false); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	state, _ := s.read(ctx)
	if state.Highest != mark {
		t.Fatal("the rolled-back reset changed the mark")
	}
	var revoked []catalogRecoveryEvent
	if err := s.db.C(catalogRevokedCollection).Find(ctx, nil, &revoked); err != nil || len(revoked) != 0 {
		t.Fatal(err)
	}
	// A refresh committing while the target was fetched offline: the reset
	// detects the changed state and retires nothing.
	newest, high := catalogExample(t, "20261212130000")
	raced := s
	raced.verifier = &concurrentCatalogVerifier{before: func() {
		if _, err := s.accept(ctx, newest); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := raced.resetSerial(ctx, "operator", q, target, false); !errors.Is(err, errCatalogChanged) {
		t.Fatal(err)
	}
	state, _ = s.read(ctx)
	if state.Highest != high {
		t.Fatal("the raced reset changed the mark")
	}
}

// With no catalog (no reader, or mode off) there is no approval: a validly
// labelled artifact of a catalog-only package is refused at enqueue even though
// the artifact contract accepts any slug of a known family, while a built-in
// package imports exactly as in v0.15.1.
func TestPGCatalogOffRefusesNonBuiltin(t *testing.T) {
	db, jobs := pgFixture(t)
	ctx := t.Context()
	svc, _ := pgService(t, db, jobs)
	const slug = "debian-14-desktop"
	raw, sums, disk := golden14Desktop(t)
	tag := ImageTagFor(slug, "os", "", "20261111000000", strings.Repeat("a", 40))
	outer := artifactManifest(raw, sums, disk, false)
	oci, err := json.Marshal(outer)
	if err != nil {
		t.Fatal(err)
	}
	digest := catalogDigest(oci)
	reg := &catalogLineRegistry{}
	reg.add("proxcloud-vm-"+slug, digest, "2026-11-11T01:00:00Z", tag, outer, raw, sums)
	raw13, sums13, disk13 := golden(t, "os")
	reg.add("proxcloud-vm-debian-13", dg('1'), "2026-11-11T01:00:00Z", "debian-13-os-20261111000000-aaaaaaaaaaaa",
		artifactManifest(raw13, sums13, disk13, false), raw13, sums13)
	svc.SetRegistryFactory(func(string) (Registry, error) { return reg, nil })
	foreign := VMRequest{Package: "proxcloud-vm-" + slug, Digest: digest, ConfirmDigest: digest, ServiceID: strings.Repeat("svc", 40),
		Node: "pve1", ImportStorage: "nas-import", DiskStorage: "local-zfs"}
	for name, reader := range map[string]*CatalogReader{
		"no reader": nil,
		"mode off":  {store: catalogStore{db: db, policy: catalogPolicy{mode: catalogOff, floor: "20261212090000"}}, now: time.Now},
	} {
		svc.Catalog = reader
		var le *LifecycleError
		if _, err := svc.EnqueueVM(ctx, foreign, "admin"); !errors.As(err, &le) || le.Code != "catalog_entry_not_approved" {
			t.Fatalf("%s: catalog-only package enqueued without a catalog: %v", name, err)
		}
	}
	svc.Catalog = nil
	if _, err := svc.EnqueueVM(ctx, VMRequest{Package: "proxcloud-vm-debian-13", Digest: dg('1'), ConfirmDigest: dg('1'),
		ServiceID: strings.Repeat("svc", 40), Node: "pve1", ImportStorage: "nas-import", DiskStorage: "local-zfs"}, "admin"); err != nil {
		t.Fatalf("built-in import without a catalog: %v", err)
	}
}
