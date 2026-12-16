package templateupdates

// Opt-in REAL PostgreSQL tests (TEMPLATEUPDATES_TEST_POSTGRES): the upstream
// withdrawal refusals of design 7 / D5 — import, smoke, Publish and Publish
// all answer 409 digest_withdrawn_upstream from the current verified catalog,
// the gate is inert with the catalog off or no reader, and a published
// template from a withdrawn digest is never changed automatically (the
// catalog status keeps reporting the withdrawn list with reason and advisory,
// what the UI banner reads). The local blocklist (409 digest_withdrawn) stays
// distinct: an upstream withdrawal never touches it.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// The fixture catalog's own withdrawn digest (the ubuntu-2604 entry, with its
// advisory) and one withdrawFixture adds: the cachyos image the fixture lists
// under that entry, so the refused import needs no other artifact.
const (
	fixtureWithdrawnDigest = "sha256:5d3a865bae99f5b6c3f3e512ba42a825235c76ef0be8f20739d5fdce77da6371"
	withdrawCachyDigest    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	withdrawCachyAdvisory  = catalogRepoURL + "/blob/main/docs/public-vm-sanitization.md"
	withdrawCachyReason    = "Replaced build"
)

// withdrawFixture: the fixture catalog with one more withdrawal, the cachyos
// image digest the fixture lists under that entry.
func withdrawFixture(t *testing.T, serial string) (catalogBytes, catalogMark) {
	t.Helper()
	raw, mark := catalogExample(t, serial)
	raw.Document = mutate(t, raw.Document, func(m map[string]any) {
		m["withdrawn"] = append(m["withdrawn"].([]any), map[string]any{
			"package": "proxcloud-vm-cachyos", "digest": withdrawCachyDigest,
			"since": "2026-12-12", "reason": withdrawCachyReason, "advisory": withdrawCachyAdvisory,
		})
	})
	raw.Manifest = []byte(fmt.Sprintf("fixture:%x", sha256.Sum256(raw.Document)))
	mark.Digest = catalogDigest(raw.Manifest)
	return raw, mark
}

// withdrawStore: a follow store on a fresh database with the fixture accepted.
func withdrawStore(t *testing.T, db *pgdoc.DB) (catalogStore, catalogMark) {
	t.Helper()
	ctx := t.Context()
	raw, mark := withdrawFixture(t, "20261212100000")
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, raw); err != nil {
		t.Fatal(err)
	}
	return s, mark
}

// noCatalogFetch: a reader whose registry answers nothing (every read in
// these tests must come from the stored, verified last-good).
func noCatalogFetch(store catalogStore) *CatalogReader {
	return &CatalogReader{store: store, now: time.Now,
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return catalogBytes{}, errors.New("no fetch in this test")
		})}
}

func requireWithdrawnRefusal(t *testing.T, err error) {
	t.Helper()
	var le *LifecycleError
	if !errors.As(err, &le) || le.Code != "digest_withdrawn_upstream" || le.Status != 409 {
		t.Fatalf("want 409 digest_withdrawn_upstream, got %v", err)
	}
	if le.Details["reason"] != withdrawCachyReason || le.Details["since"] != "2026-12-12" || le.Details["advisory"] != withdrawCachyAdvisory {
		t.Fatalf("refusal details: %v", le.Details)
	}
}

func cachyRequest(node string) VMRequest {
	return VMRequest{Package: "proxcloud-vm-cachyos", Digest: withdrawCachyDigest, ConfirmDigest: withdrawCachyDigest,
		ServiceID: strings.Repeat("svc", 40), Node: node, ImportStorage: "nas-import", DiskStorage: "local-zfs"}
}

// The four 409 paths — import, smoke, Publish and the advancing Publish all —
// refuse a digest the current verified catalog lists in withdrawn; the local
// blocklist stays untouched and nothing is queued.
func TestPGCatalogWithdrawalGates(t *testing.T) {
	ctx := t.Context()
	db, jobs := pgFixture(t)
	svc, _ := pgService(t, db, jobs)
	store, _ := withdrawStore(t, db)
	svc.Catalog = noCatalogFetch(store)

	// Import: refused before any registry read.
	reg := &catalogLineRegistry{}
	svc.SetRegistryFactory(func(string) (Registry, error) { return reg, nil })
	req := cachyRequest("pve1")
	_, err := svc.EnqueueVM(ctx, req, "operator")
	requireWithdrawnRefusal(t, err)
	if len(reg.reads) != 0 {
		t.Fatalf("registry read for a withdrawn digest: %v", reg.reads)
	}
	if recs, err := svc.Receipts.ByKey(ctx, req.ServiceID, req.Node, req.Digest); err != nil || len(recs) != 0 {
		t.Fatalf("receipt for a withdrawn digest: %v %v", recs, err)
	}

	// A finished import of the same digest with a passing smoke test exists
	// (a template already made from it: D5 never changes it automatically).
	p := VMPayload{Version: 1, Package: "proxcloud-vm-cachyos", Tag: "cachyos-os-20261210120000-80636584aaaa", Digest: withdrawCachyDigest,
		OS: "cachyos", Variant: "os", BuildVersion: "20261210120000", ServiceID: req.ServiceID, Node: "pve1",
		ImportStorage: "nas-import", DiskStorage: "local-zfs"}
	id := uuid.NewString()
	if err := svc.Receipts.Save(ctx, &Receipt{ID: id, Kind: "vm", Payload: p, Step: StepSucceeded, VMID: 9201,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	smokes := PGSmokes{DB: db}
	if err := smokes.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := smokes.SaveSmoke(ctx, &SmokeReceipt{ID: uuid.NewString(), ImportID: id, Step: SmokeFinished, Result: SmokePass,
		Cleaned: true, TemplateConfigDigest: "d", CreatedAt: now, FinishedAt: &now, UpdatedAt: now,
		Payload: SmokePayload{ServiceID: p.ServiceID, Node: p.Node, TemplateVMID: 9201, Digest: p.Digest}}); err != nil {
		t.Fatal(err)
	}

	// Smoke, Publish and the advancing Publish all answer 409.
	_, err = svc.EnqueueSmoke(ctx, id, SmokeNetwork{Bridge: "vmbr0", VLAN: 29}, "operator", false)
	requireWithdrawnRefusal(t, err)
	_, err = svc.Publish(ctx, nil, id, p.Digest, "operator")
	requireWithdrawnRefusal(t, err)
	in := PublishAllInput{ServiceID: p.ServiceID, Package: p.Package, Digest: p.Digest, ConfirmDigest: p.Digest,
		Nodes: []pve.Node{{Node: "pve1", Status: "online"}}}
	_, err = svc.PublishAll(ctx, nil, in, "operator", true)
	requireWithdrawnRefusal(t, err)
	var queued int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM durable_job`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("jobs queued for a withdrawn digest: %d %v", queued, err)
	}
	// The local blocklist stays untouched by the upstream withdrawal.
	if b, err := svc.Receipts.Blocked(ctx, withdrawCachyDigest); err != nil || b != nil {
		t.Fatalf("upstream withdrawal touched the local blocklist: %v %v", b, err)
	}

	// The catalog status keeps reporting the list: the reason and the advisory
	// the UI banner (E3) shows next to the existing Withdraw action.
	st, err := svc.CatalogStatus(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var found *catalogWithdrawal
	for i := range st.Withdrawn {
		if st.Withdrawn[i].Digest == withdrawCachyDigest {
			found = &st.Withdrawn[i]
		}
	}
	if found == nil || found.Reason != withdrawCachyReason || found.Advisory != withdrawCachyAdvisory || found.Package != "proxcloud-vm-cachyos" {
		t.Fatalf("withdrawn not reported: %+v", st.Withdrawn)
	}

	// The fixture's own ubuntu withdrawal (with its advisory) refuses the
	// same way.
	ubuntuReq := VMRequest{Package: "proxcloud-vm-ubuntu-2604", Digest: fixtureWithdrawnDigest, ConfirmDigest: fixtureWithdrawnDigest,
		ServiceID: req.ServiceID, Node: "pve1", ImportStorage: "nas-import", DiskStorage: "local-zfs"}
	_, err = svc.EnqueueVM(ctx, ubuntuReq, "operator")
	var le *LifecycleError
	if !errors.As(err, &le) || le.Code != "digest_withdrawn_upstream" || le.Status != 409 || le.Details["advisory"] == nil {
		t.Fatalf("fixture withdrawal: %v", err)
	}

	// A later catalog whose withdrawn list no longer names the digest: the
	// gate passes it into the import, which then fails its own terms because
	// the fake registry does not hold those bytes — the non-withdrawal
	// refusal is the proof the gate let it through.
	later := mustLaterCatalog(t)
	if _, err := store.accept(ctx, later); err != nil {
		t.Fatal(err)
	}
	_, err = svc.EnqueueVM(ctx, req, "operator")
	if errors.As(err, &le) && le.Code == "digest_withdrawn_upstream" {
		t.Fatalf("unwithdrawn digest refused by the gate: %v", err)
	}

	// Pinned: the gate reads the pinned document the same way. A pin selects
	// a digest and only an accepted candidate becomes the last-good, so the
	// pin store holds exactly the pinned bytes on its own database.
	pinDB, _ := pgFixture(t)
	raw, mark := withdrawFixture(t, "20261212100000")
	pin := catalogStore{db: pinDB, policy: catalogPolicy{mode: catalogPinned, pin: mark.Digest, floor: "20261212090000"}, verifier: catalogTestVerifier{}}
	if err := pin.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pin.accept(ctx, raw); err != nil {
		t.Fatal(err)
	}
	svc.Catalog = noCatalogFetch(pin)
	_, err = svc.EnqueueVM(ctx, req, "operator")
	requireWithdrawnRefusal(t, err)
	svc.Catalog = noCatalogFetch(store)

	// Off (and no reader at all): the gate is inert, exactly v0.15.1 — the
	// digest the catalog had withdrawn imports like any built-in package.
	// The registry serves the golden bytes under the withdrawn digest itself
	// with a tag that belongs to it (a built-in import of those bytes), so
	// the import runs to its job.
	svc.SetRegistryFactory(func(string) (Registry, error) {
		raw, sums, disk := golden(t, "os")
		reg := &catalogLineRegistry{}
		reg.add("proxcloud-vm-debian-13", withdrawCachyDigest, "2026-11-11T01:00:00Z",
			"debian-13-os-20261111000000-aaaaaaaaaaaa", artifactManifest(raw, sums, disk, false), raw, sums)
		return reg, nil
	})
	offReq := cachyRequest("pve2")
	offReq.Package = "proxcloud-vm-debian-13"
	for name, mode := range map[string]*CatalogReader{"no reader": nil, "mode off": {store: catalogStore{db: db, policy: catalogPolicy{mode: catalogOff, floor: "20261212090000"}}, now: time.Now}} {
		svc.Catalog = mode
		if _, err := svc.EnqueueVM(ctx, offReq, "operator"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		offReq.Node = "pve3"
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM durable_job`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("off-mode imports did not queue their jobs: %d %v", n, err)
	}
}

// mustLaterCatalog: the fixture with a higher serial and the cachyos digest
// removed from the withdrawn list (the ubuntu entry keeps its own).
func mustLaterCatalog(t *testing.T) catalogBytes {
	t.Helper()
	raw, _ := catalogExample(t, "20261212110000")
	raw.Document = mutate(t, raw.Document, func(m map[string]any) {
		m["withdrawn"] = m["withdrawn"].([]any)[:1]
	})
	raw.Manifest = []byte(fmt.Sprintf("fixture:%x", sha256.Sum256(raw.Document)))
	return raw
}
