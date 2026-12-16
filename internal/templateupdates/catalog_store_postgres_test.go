package templateupdates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Synthetic offline verifier for storage tests only. The manifest and bundle
// here deliberately aren't real OCI/Sigstore artifacts: the fixture manifest
// is the hash label of the document and the bundle is a fixed string.
type catalogTestVerifier struct{}

func (catalogTestVerifier) verifyCatalog(_ context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	if !bytes.Equal(raw.Bundle, []byte("test bundle")) || !bytes.Equal(raw.Manifest, []byte(fmt.Sprintf("fixture:%x", sha256.Sum256(raw.Document)))) {
		return nil, catalogSigningTimes{}, errors.New("fixture verification failed")
	}
	d, err := parseCatalogDocument(raw.Document)
	if err != nil {
		return nil, catalogSigningTimes{}, err
	}
	return d, catalogSigningTimes{NotBefore: d.GeneratedAt.Add(-time.Minute), Verified: []time.Time{d.GeneratedAt}}, nil
}

func catalogExample(t *testing.T, serial string) (catalogBytes, catalogMark) {
	t.Helper()
	stamp, ok := catalogStamp(serial)
	if !ok {
		t.Fatal("bad test serial")
	}
	doc := mutate(t, catalogFixture(t), func(m map[string]any) { m["serial"] = serial; m["generated_at"] = stamp.Format(time.RFC3339) })
	raw := catalogBytes{Document: doc, Manifest: []byte(fmt.Sprintf("fixture:%x", sha256.Sum256(doc))), Bundle: []byte("test bundle")}
	return raw, catalogMark{Serial: serial, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(raw.Manifest))}
}

func TestPGCatalogFloorUpgrade(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	const floor = "20261212090000"
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: "20261211090000"}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.lastGood(ctx); err == nil || err.Error() != "catalog_unavailable" {
		t.Fatalf("empty: %v", err)
	}
	s.policy.floor = floor
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := s.read(ctx)
	if err != nil || state.Highest != (catalogMark{Serial: floor}) || state.LastGood != nil {
		t.Fatalf("floor upgrade: %+v %v", state.Highest, err)
	}
	first, mark := catalogExample(t, floor)
	if _, err := s.accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	s.policy.floor = "20261213090000"
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	state, err = s.read(ctx)
	if err != nil || state.Highest != mark || state.LastGood == nil || !bytes.Equal(state.LastGood.Document, first.Document) {
		t.Fatal("populated row was overwritten")
	}
	if _, _, err = s.lastGood(ctx); err == nil || err.Error() != "catalog_below_floor" {
		t.Fatalf("old cached bytes: %v", err)
	}
	newer, _ := catalogExample(t, s.policy.floor)
	if _, err = s.accept(ctx, newer); err != nil {
		t.Fatal(err)
	}
}

func TestPGCatalogPinAndRevocation(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	const floor = "20261212090000"
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: floor}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	first, old := catalogExample(t, floor)
	latest, high := catalogExample(t, "20261212100000")
	if _, err := s.accept(ctx, latest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.accept(ctx, first); err == nil || err.Error() != "catalog_downgrade" {
		t.Fatalf("unexpected downgrade: %v", err)
	}
	bad := first
	bad.Bundle = []byte("wrong")
	if _, err := s.accept(ctx, bad); err == nil || err.Error() != "fixture verification failed" {
		t.Fatalf("verification: %v", err)
	}
	if doc, _, err := s.lastGood(ctx); err != nil || doc.Serial != high.Serial {
		t.Fatalf("last-good changed on failure: %v", err)
	}
	pin := s
	pin.policy = catalogPolicy{mode: catalogPinned, pin: old.Digest, floor: floor}
	if _, err := pin.accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	if doc, _, err := pin.lastGood(ctx); err != nil || doc.Serial != old.Serial {
		t.Fatalf("pin: %v", err)
	}
	state, err := s.read(ctx)
	if err != nil || state.Highest != high || !bytes.Equal(state.LastGood.Manifest, first.Manifest) {
		t.Fatal("older pin overwrote high water or stored wrong bytes")
	}
	if _, _, err := s.lastGood(ctx); err == nil || err.Error() != "catalog_downgrade" {
		t.Fatalf("old pin on follow: %v", err)
	}
	if _, err := s.accept(ctx, latest); err != nil {
		t.Fatal(err)
	}
	state, err = s.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.LastGood.Bundle = []byte("changed")
	if err = db.C(catalogCollection).Upsert(ctx, catalogRow, state); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.lastGood(ctx); err == nil || err.Error() != "fixture verification failed" {
		t.Fatalf("last-good not checked: %v", err)
	}
}

func TestPGCatalogConcurrentRefresh(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	const floor = "20261212090000"
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: floor}, verifier: catalogTestVerifier{}}
	if err := s.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		raw, _ := catalogExample(t, fmt.Sprintf("202612120900%02d", i))
		wg.Go(func() {
			if _, err := s.accept(ctx, raw); err != nil && err.Error() != "catalog_downgrade" {
				t.Errorf("refresh: %v", err)
			}
		})
	}
	wg.Wait()
	doc, _, err := s.lastGood(ctx)
	if err != nil || doc.Serial != "20261212090011" {
		t.Fatalf("newest not retained: %v", err)
	}
}

func TestCatalogNoUnverifiedFallback(t *testing.T) {
	raw, _ := catalogExample(t, "20261212090000")
	var off catalogStore
	if _, _, err := off.lastGood(t.Context()); err == nil || err.Error() != "catalog_disabled" {
		t.Fatal(err)
	}
	if _, err := off.accept(t.Context(), raw); err == nil || err.Error() != "catalog_disabled" {
		t.Fatal(err)
	}
	s := catalogStore{policy: catalogPolicy{mode: catalogFollow, floor: "20261212090000"}}
	if _, err := s.accept(t.Context(), raw); err == nil || err.Error() != "catalog_verifier_unavailable" {
		t.Fatal(err)
	}
	for _, bad := range []catalogBytes{{}, {Document: raw.Document, Bundle: make([]byte, catalogBundleLimit+1), Manifest: raw.Manifest}, {Document: make([]byte, maxCatalogBytes+1), Bundle: raw.Bundle, Manifest: raw.Manifest}, {Document: raw.Document, Bundle: raw.Bundle, Manifest: make([]byte, catalogManifestLimit+1)}} {
		if _, err := s.accept(t.Context(), bad); err == nil || err.Error() != "catalog_invalid_size" {
			t.Fatalf("invalid envelope: %v", err)
		}
	}
}
