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
	catalogCollection    = "templateCatalog"
	catalogRow           = "v1"
	catalogLock          = "template-catalog:v1"
	catalogManifestLimit = 64 << 10
	catalogBundleLimit   = 64 << 10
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

// verifyAndCheck is shared by refresh and last-good reload. Verification is
// local and happens before taking the DB lock. A reload rechecks the exact
// stored bytes and cannot promote an old pin to a newer serial.
func (s catalogStore) verifyAndCheck(ctx context.Context, raw catalogBytes, store bool) (*catalogDocument, catalogSigningTimes, error) {
	if _, enabled := s.policy.reference(); !enabled {
		return nil, catalogSigningTimes{}, errors.New("catalog_disabled")
	}
	if len(raw.Manifest) == 0 || len(raw.Manifest) > catalogManifestLimit || len(raw.Document) == 0 || len(raw.Document) > maxCatalogBytes || len(raw.Bundle) == 0 || len(raw.Bundle) > catalogBundleLimit {
		return nil, catalogSigningTimes{}, errors.New("catalog_invalid_size")
	}
	if s.verifier == nil {
		return nil, catalogSigningTimes{}, errors.New("catalog_verifier_unavailable")
	}
	doc, times, err := s.verifier.verifyCatalog(ctx, raw)
	if err != nil || doc == nil {
		return nil, catalogSigningTimes{}, err
	}
	candidate := catalogMark{Serial: doc.Serial, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(raw.Manifest))}
	if s.db == nil {
		return nil, catalogSigningTimes{}, errCatalogStoreUnavailable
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
		next, err := s.policy.nextMark(state.Highest, candidate, times)
		if err != nil {
			return err
		}
		if !store {
			if next != state.Highest {
				return errors.New("catalog_invalid_high_water_mark")
			}
			return nil
		}
		state.Highest = next
		state.LastGood = &raw
		return s.db.C(catalogCollection).Upsert(tc, catalogRow, state)
	})
	if err != nil {
		return nil, catalogSigningTimes{}, err
	}
	doc.Digest = candidate.Digest
	return doc, times, nil
}

func (s catalogStore) accept(ctx context.Context, raw catalogBytes) (*catalogDocument, error) {
	doc, _, err := s.verifyAndCheck(ctx, raw, true)
	return doc, err
}

// acceptWithTimes is accept plus the verified signing times of the accepted
// candidate, for the panel's signed-time column.
func (s catalogStore) acceptWithTimes(ctx context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	return s.verifyAndCheck(ctx, raw, true)
}

func (s catalogStore) lastGood(ctx context.Context) (*catalogDocument, *catalogSigningTimes, error) {
	if _, enabled := s.policy.reference(); !enabled {
		return nil, nil, errors.New("catalog_disabled")
	}
	for attempt := 0; attempt < 2; attempt++ {
		state, err := s.read(ctx)
		if err != nil {
			return nil, nil, err
		}
		if state.LastGood == nil {
			return nil, nil, errors.New("catalog_unavailable")
		}
		doc, times, err := s.verifyAndCheck(ctx, *state.LastGood, false)
		if !errors.Is(err, errCatalogChanged) {
			if err != nil {
				return nil, nil, err
			}
			return doc, &times, nil
		}
	}
	return nil, nil, errCatalogChanged
}
