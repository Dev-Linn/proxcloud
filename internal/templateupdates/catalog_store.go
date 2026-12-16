package templateupdates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

const (
	catalogCollection = "templateCatalog"
	catalogRow        = "v1"
	// catalogRevokedCollection holds the digests a serial reset retired
	// (design 6.3): keyed by digest, insert-only, so a revoked catalog can
	// never come back through the pointer, a pin or a mirror.
	catalogRevokedCollection = "templateCatalogRevoked"
	catalogLock              = "template-catalog:v1"
	catalogManifestLimit     = 64 << 10
	catalogBundleLimit       = 64 << 10
)

// Keep exact bytes, including the signed manifest. JSONB would reorder keys
// and normalize whitespace if these were stored as raw JSON objects.
type catalogBytes struct {
	Manifest []byte `json:"manifest"`
	Document []byte `json:"document"`
	Bundle   []byte `json:"bundle"`
}

type catalogState struct {
	Highest  catalogMark   `json:"highest"`
	LastGood *catalogBytes `json:"lastGood,omitempty"`
}

// The offline verifier authenticates the manifest with the catalog workflow
// identity, binds the layer to the document and checks the provenance against
// its source. Do not supply a transport or a parser in place of a verifier.
type catalogVerifier interface {
	verifyCatalog(context.Context, catalogBytes) (*catalogDocument, catalogSigningTimes, error)
}

type catalogStore struct {
	db       *pgdoc.DB
	policy   catalogPolicy
	verifier catalogVerifier
}

// errCatalogStoreUnavailable: a reader built without a database (only a test or a
// misconfigured caller does that) refuses instead of dereferencing a nil store.
var errCatalogStoreUnavailable = errors.New("catalog_store_unavailable")

func (s catalogStore) ensure(ctx context.Context) error {
	if s.db == nil {
		return errCatalogStoreUnavailable
	}
	if _, ok := catalogStamp(s.policy.floor); !ok {
		return errors.New("catalog_invalid_floor")
	}
	if err := s.db.C(catalogCollection).Ensure(ctx); err != nil {
		return err
	}
	return s.db.WithTx(ctx, func(tc context.Context) error {
		if err := s.db.LockXact(tc, catalogLock); err != nil {
			return err
		}
		// The catalog tables (state, revocations, entry decisions and their
		// history, the display baselines and the audit events they write)
		// exist before the first read or decision, like the other
		// template-update stores.
		for _, collection := range []string{catalogCollection, catalogRevokedCollection, catalogEntryCollection, catalogDecisionLog, catalogDisplayCollection, "auditEvent"} {
			if err := s.db.C(collection).Ensure(tc); err != nil {
				return err
			}
		}
		var state catalogState
		found, err := s.db.C(catalogCollection).Get(tc, catalogRow, &state)
		if err != nil {
			return err
		}
		if found {
			if !state.valid() {
				return errors.New("catalog_invalid_high_water_mark")
			}
			// Sites that have never fetched anything can still have an earlier
			// release's initial floor. Never lower a floor or clear a real mark.
			if state.LastGood != nil || state.Highest.Serial >= s.policy.floor {
				return nil
			}
		}
		state.Highest.Serial = s.policy.floor
		return s.db.C(catalogCollection).Upsert(tc, catalogRow, state)
	})
}

func (s catalogState) valid() bool {
	if _, ok := catalogStamp(s.Highest.Serial); !ok {
		return false
	}
	if s.LastGood == nil {
		return s.Highest.Digest == ""
	}
	return digestRE.MatchString(s.Highest.Digest)
}

func (s catalogStore) read(ctx context.Context) (catalogState, error) {
	var state catalogState
	if s.db == nil {
		return state, errCatalogStoreUnavailable
	}
	found, err := s.db.C(catalogCollection).Get(ctx, catalogRow, &state)
	if err != nil {
		return catalogState{}, err
	}
	if !found || !state.valid() {
		return catalogState{}, errors.New("catalog_invalid_high_water_mark")
	}
	return state, nil
}

var errCatalogChanged = errors.New("catalog_state_changed")

// A reload rechecks the exact stored bytes and cannot promote an old pin to a
// newer serial. When the stored bytes match, visit runs under the same lock
// on the re-verified document and the active mark (the inventory and the
// decisions read together with it).
func (s catalogStore) verifyAndCheck(ctx context.Context, raw catalogBytes, store bool, visit catalogVisitor) (*catalogDocument, catalogSigningTimes, error) {
	doc, times, candidate, err := s.verifyCandidate(ctx, raw)
	if err != nil {
		return nil, catalogSigningTimes{}, err
	}
	err = s.db.WithTx(ctx, func(tc context.Context) error {
		if err := s.db.LockXact(tc, catalogLock); err != nil {
			return err
		}
		state, err := s.read(tc)
		if err != nil {
			return err
		}
		// Another refresh may have committed during offline verification.
		// Detect that before comparing serials so a stale snapshot does not
		// look like an actual downgrade or revocation.
		if !store && (state.LastGood == nil || !bytes.Equal(state.LastGood.Manifest, raw.Manifest) ||
			!bytes.Equal(state.LastGood.Document, raw.Document) || !bytes.Equal(state.LastGood.Bundle, raw.Bundle)) {
			return errCatalogChanged
		}
		if err := s.checkNotRevoked(tc, candidate.Digest); err != nil {
			return err
		}
		next, err := s.policy.nextMark(state.Highest, candidate, times)
		if err != nil {
			return err
		}
		if !store {
			if next != state.Highest {
				return errors.New("catalog_invalid_high_water_mark")
			}
			if visit != nil {
				return visit(tc, doc, candidate, state.Highest)
			}
			return nil
		}
		state.Highest = next
		state.LastGood = &raw
		return s.saveCatalog(tc, state, raw, doc)
	})
	if err != nil {
		return nil, catalogSigningTimes{}, err
	}
	doc.Digest = candidate.Digest
	return doc, times, nil
}

// verifyCandidate is the offline half of verification (bounds, the signer
// policy, the serial policy's inputs). Every write path — a refresh, a last-good
// reload and a serial reset — verifies the same way before taking the lock.
func (s catalogStore) verifyCandidate(ctx context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, catalogMark, error) {
	if _, enabled := s.policy.reference(); !enabled {
		return nil, catalogSigningTimes{}, catalogMark{}, errors.New("catalog_disabled")
	}
	if len(raw.Manifest) == 0 || len(raw.Manifest) > catalogManifestLimit || len(raw.Document) == 0 || len(raw.Document) > maxCatalogBytes || len(raw.Bundle) == 0 || len(raw.Bundle) > catalogBundleLimit {
		return nil, catalogSigningTimes{}, catalogMark{}, errors.New("catalog_invalid_size")
	}
	if s.verifier == nil {
		return nil, catalogSigningTimes{}, catalogMark{}, errors.New("catalog_verifier_unavailable")
	}
	if s.db == nil {
		return nil, catalogSigningTimes{}, catalogMark{}, errCatalogStoreUnavailable
	}
	doc, times, err := s.verifier.verifyCatalog(ctx, raw)
	if err != nil {
		return nil, catalogSigningTimes{}, catalogMark{}, err
	}
	if doc == nil {
		return nil, catalogSigningTimes{}, catalogMark{}, errors.New("catalog_invalid_candidate")
	}
	return doc, times, catalogMark{Serial: doc.Serial, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(raw.Manifest))}, nil
}

// A serial reset retires a digest here (design 6.3). The record is the
// audited event itself (see catalog_recovery.go), insert-only by digest.

func (s catalogStore) checkNotRevoked(ctx context.Context, digest string) error {
	var row pgdoc.M
	found, err := s.db.C(catalogRevokedCollection).Get(ctx, digest, &row)
	if err != nil {
		return err
	}
	if found {
		return errCatalogRevokedLocally
	}
	return nil
}

type catalogVisitor func(ctx context.Context, doc *catalogDocument, active, highest catalogMark) error

// accept stores a verified candidate (the reader's refresh path).
func (s catalogStore) accept(ctx context.Context, raw catalogBytes) (*catalogDocument, error) {
	doc, _, err := s.verifyAndCheck(ctx, raw, true, nil)
	return doc, err
}

// withLastGood re-verifies the stored bytes (the two attempts ride out a
// refresh committing meanwhile, as in lastGood) and runs visit under the same
// transaction lock on the verified document, the mark the document itself
// carries (a pin can select an older digest) and the stored high-water mark.
func (s catalogStore) withLastGood(ctx context.Context, visit catalogVisitor) (*catalogDocument, catalogSigningTimes, error) {
	if _, enabled := s.policy.reference(); !enabled {
		return nil, catalogSigningTimes{}, errors.New("catalog_disabled")
	}
	for attempt := 0; attempt < 2; attempt++ {
		state, err := s.read(ctx)
		if err != nil {
			return nil, catalogSigningTimes{}, err
		}
		if state.LastGood == nil {
			return nil, catalogSigningTimes{}, errors.New("catalog_unavailable")
		}
		doc, times, err := s.verifyAndCheck(ctx, *state.LastGood, false, visit)
		if !errors.Is(err, errCatalogChanged) {
			if err != nil {
				return nil, catalogSigningTimes{}, err
			}
			return doc, times, nil
		}
	}
	return nil, catalogSigningTimes{}, errCatalogChanged
}

// acceptWithTimes is accept plus the verified signing times of the accepted
// candidate, for the panel's signed-time column.
func (s catalogStore) acceptWithTimes(ctx context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	return s.verifyAndCheck(ctx, raw, true, nil)
}

func (s catalogStore) lastGood(ctx context.Context) (*catalogDocument, *catalogSigningTimes, error) {
	doc, times, err := s.withLastGood(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	return doc, &times, nil
}
