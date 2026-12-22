package templateupdates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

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

// CatalogUploadMark is the stored proof of the last accepted upload.
type CatalogUploadMark struct {
	Actor string `json:"actor"`
	At    string `json:"at"`
}

// catalogUploadMarkDoc is the stored form (the time is RFC 3339 UTC).
type catalogUploadMarkDoc struct {
	Actor string `json:"actor"`
	At    string `json:"at"`
}

type catalogState struct {
	Highest  catalogMark   `json:"highest"`
	LastGood *catalogBytes `json:"lastGood,omitempty"`
	// LastUpload names the actor and time of the most recent accepted upload
	// (air-gapped sites, design 6.5); it names where the stored last-good came
	// from and is cleared when a registry read is accepted (kept by a serial
	// reset, an operator action like the upload), so GET catalog reports the
	// source "uploaded" only while that is still true.
	LastUpload *catalogUploadMarkDoc `json:"lastUpload,omitempty"`
	// RefusedCandidate is the standing tamper alarm of an upload or a serial
	// reset (raiseAlarm). The reader keeps its own refresh failure in memory:
	// the next read repeats it, an operator's upload is not repeated.
	RefusedCandidate *CatalogRefusedCandidate `json:"refusedCandidate,omitempty"`
}

// CatalogRefusedCandidate names a correctly signed catalog that an operator
// supplied and the serial policy refused as an equivocation or a downgrade.
type CatalogRefusedCandidate struct {
	Code   string `json:"code"`
	Serial string `json:"serial"`
	Digest string `json:"digest"`
	Actor  string `json:"actor"`
	At     string `json:"at"`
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
var errCatalogStoreUnavailable = catalogCode("catalog_store_unavailable")

// errCatalogUpload: the upload body's fields failed the basic shape (an empty
// or over-bounded base64 field). The admin adapter answers this 400; anything
// the verification or the serial policy refuses keeps its own code
// (catalogDecisionError).
var errCatalogUpload = catalogCode("catalog_invalid_upload")

// catalogUploadRequest is POST /admin/template-updates/catalog/upload (design
// 6.5, v0.15.3): the exact three artifact files — catalog.json, the signed
// manifest.json bytes (what `oras manifest fetch` of the same digest prints)
// and the sigstore bundle.json bytes — each base64 (standard alphabet,
// padding). Nothing is derived from the other fields; uploadedBytes binds
// them together exactly like the fetch path does.
type catalogUploadRequest struct {
	DocumentB64 string `json:"catalog"`
	ManifestB64 string `json:"manifest"`
	BundleB64   string `json:"bundle"`
}

func (q catalogUploadRequest) bytes() (catalogBytes, error) {
	decode := func(s string, limit int64) ([]byte, error) {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, errCatalogUpload
		}
		if len(b) == 0 || int64(len(b)) > limit {
			return nil, errCatalogUpload
		}
		return b, nil
	}
	document, err := decode(q.DocumentB64, maxCatalogBytes)
	if err != nil {
		return catalogBytes{}, err
	}
	manifest, err := decode(q.ManifestB64, catalogManifestLimit)
	if err != nil {
		return catalogBytes{}, err
	}
	bundle, err := decode(q.BundleB64, catalogBundleLimit)
	if err != nil {
		return catalogBytes{}, err
	}
	return uploadedBytes(manifest, document, bundle)
}

// uploadedBytes binds the three uploaded files exactly as the registry fetch
// path binds its responses, with the fetch path's own checks: the manifest is
// bounded like any manifest read and IS the attested artifact (its sha256 is
// the accepted digest — the signature's attested digest comes next, from the
// bundle's statement subject, which must equal the hash of these exact
// manifest bytes), its single catalog.json layer names the uploaded catalog
// bytes by digest and size, and the bounds match the fetch path's. The
// document itself is not parsed here; the verifier and the fetch path do that
// after the signature check.
func uploadedBytes(manifest, document, bundle []byte) (catalogBytes, error) {
	if len(manifest) == 0 || int64(len(manifest)) > catalogManifestLimit {
		return catalogBytes{}, errCatalogUpload
	}
	// No digest-vs-reference check here: the manifest is its own reference, so
	// such a check would be a tautology. The bundle must attest exactly these
	// manifest bytes (the verifier's statement-subject comparison, like the
	// fetch path's blob digest binding).
	// A manifest that is not the bounded catalog manifest shape keeps the
	// shared check's own code (catalogLayerShape: catalog_invalid_manifest /
	// catalog_invalid_size — a malformed upload is a 400 the operator can act
	// on); the binding of the uploaded catalog.json to the manifest's layer
	// stays the generic upload refusal.
	if err := catalogLayerShape(manifest); err != nil {
		return catalogBytes{}, err
	}
	if err := checkCatalogLayer(manifest, document, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes); err != nil {
		return catalogBytes{}, errCatalogUpload
	}
	return catalogBytes{Manifest: manifest, Document: document, Bundle: bundle}, nil
}

// upload accepts an uploaded candidate through the exact fetch path
// (verifyCandidate, then the same lock → revocation → nextMark → save →
// audit sequence in ONE transaction under catalogLock), so approvals,
// withdrawals, the display audit and the refusal audit behave exactly as for
// a fetched catalog. The whole policy applies, including the pin rule: in
// "pinned" mode an upload must be the configured pin (a pinned site
// deliberately follows one digest; moving is the serial reset's job), and in
// "off" mode there is no reader at all, so the endpoint stays inert
// (catalog_disabled before anything is read or written).
//
// A reader on the release-placeholder floor has no verifier and refuses with
// catalog_verifier_unavailable.
func (s catalogStore) upload(ctx context.Context, actor string, q catalogUploadRequest) (catalogMark, *catalogDocument, error) {
	if s.db == nil || s.verifier == nil {
		return catalogMark{}, nil, errCatalogStoreUnavailable
	}
	if _, enabled := s.policy.reference(); !enabled {
		return catalogMark{}, nil, catalogCode("catalog_disabled")
	}
	raw, err := q.bytes()
	if err != nil {
		s.auditRefusal(ctx, catalogUploadAction, "uploaded", actor, err, catalogMark{})
		return catalogMark{}, nil, err
	}
	doc, times, candidate, err := s.verifyCandidate(ctx, raw)
	if err != nil {
		s.auditRefusal(ctx, catalogUploadAction, "uploaded", actor, err, candidate)
		return catalogMark{}, nil, err
	}
	var mark catalogMark
	err = s.db.WithTx(ctx, func(tc context.Context) error {
		if err := s.db.LockXact(tc, catalogLock); err != nil {
			return err
		}
		state, err := s.read(tc)
		if err != nil {
			return err
		}
		if err := s.checkNotRevoked(tc, candidate.Digest); err != nil {
			return err
		}
		// The exact high-water write of verifyAndCheck: the mark only ever
		// moves FORWARD. A pinned upload of an older pin (nextMark keeps the
		// higher mark there) must not lower state.Highest and re-open
		// downgrades for a later follow-mode read.
		next, err := s.policy.nextMark(state.Highest, candidate, times)
		if err != nil {
			return err
		}
		before := state.Highest
		state.Highest, state.LastGood, state.RefusedCandidate = next, &raw, nil
		state.LastUpload = &catalogUploadMarkDoc{Actor: actor, At: time.Now().UTC().Format(time.RFC3339)}
		// The acceptance writes exactly what a fetch writes: the display
		// baselines and their audit events, then the state row, in this
		// transaction under catalogLock.
		if err := s.saveCatalog(tc, state, raw, doc); err != nil {
			return err
		}
		return s.auditUpload(tc, actor, before, candidate)
	})
	if err != nil {
		// A refusal of the candidate is audited as one FAILURE operator event
		// with the real actor, the fixed code and the candidate's serial and
		// digest (parsed and verified by here); never the uploaded bytes. It
		// is written outside the rolled-back transaction so it survives. An
		// equivocation or a downgrade also raises the alarm of GET catalog.
		s.auditRefusal(ctx, catalogUploadAction, "uploaded", actor, err, candidate)
		return catalogMark{}, nil, err
	}
	mark = candidate
	return mark, doc, nil
}

func (s catalogStore) ensure(ctx context.Context) error {
	if s.db == nil {
		return errCatalogStoreUnavailable
	}
	if _, ok := catalogStamp(s.policy.floor); !ok {
		return catalogCode("catalog_invalid_floor")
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
				return catalogCode("catalog_invalid_high_water_mark")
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
		return catalogState{}, catalogCode("catalog_invalid_high_water_mark")
	}
	return state, nil
}

var errCatalogChanged = catalogCode("catalog_state_changed")

// A reload rechecks the exact stored bytes and cannot promote an old pin to a
// newer serial. When the stored bytes match, visit runs under the same lock
// on the re-verified document and the active mark (the inventory and the
// decisions read together with it).
func (s catalogStore) verifyAndCheck(ctx context.Context, raw catalogBytes, store bool, visit catalogVisitor) (*catalogDocument, catalogSigningTimes, catalogMark, error) {
	doc, times, candidate, err := s.verifyCandidate(ctx, raw)
	if err != nil {
		return nil, catalogSigningTimes{}, catalogMark{}, err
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
				return catalogCode("catalog_invalid_high_water_mark")
			}
			if visit != nil {
				return visit(tc, doc, candidate, state.Highest)
			}
			return nil
		}
		if next != state.Highest {
			// A re-read of the same catalog leaves an alarm standing: it says
			// nothing about the candidate the operator was given.
			state.RefusedCandidate = nil
		}
		state.Highest = next
		state.LastGood = &raw
		// A registry acceptance supersedes any earlier upload: the last-good
		// is no longer uploaded bytes.
		state.LastUpload = nil
		return s.saveCatalog(tc, state, raw, doc)
	})
	if err != nil {
		return nil, catalogSigningTimes{}, catalogMark{}, err
	}
	doc.Digest = candidate.Digest
	return doc, times, candidate, nil
}

// verifyCandidate is the offline half of verification (bounds, the signer
// policy, the serial policy's inputs). Every write path — a refresh, a last-good
// reload and a serial reset — verifies the same way before taking the lock.
// The candidate's serial and digest are computed from the verified document
// and the manifest's sha256, so every caller of verifyAndCheck knows them
// even when verification later refuses (a serial reset audits a refused
// target with them).
func (s catalogStore) verifyCandidate(ctx context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, catalogMark, error) {
	if _, enabled := s.policy.reference(); !enabled {
		return nil, catalogSigningTimes{}, catalogMark{}, catalogCode("catalog_disabled")
	}
	if len(raw.Manifest) == 0 || len(raw.Manifest) > catalogManifestLimit || len(raw.Document) == 0 || len(raw.Document) > maxCatalogBytes || len(raw.Bundle) == 0 || len(raw.Bundle) > catalogBundleLimit {
		return nil, catalogSigningTimes{}, catalogMark{}, catalogCode("catalog_invalid_size")
	}
	if s.verifier == nil {
		return nil, catalogSigningTimes{}, catalogMark{}, catalogCode("catalog_verifier_unavailable")
	}
	if s.db == nil {
		return nil, catalogSigningTimes{}, catalogMark{}, errCatalogStoreUnavailable
	}
	// On a refusal the mark still carries the manifest digest (never the
	// serial of an unverified document): the refusal audit names it.
	manifestMark := catalogMark{Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(raw.Manifest))}
	doc, times, err := s.verifier.verifyCatalog(ctx, raw)
	if err != nil {
		return nil, catalogSigningTimes{}, manifestMark, err
	}
	if doc == nil {
		return nil, catalogSigningTimes{}, manifestMark, catalogCode("catalog_invalid_candidate")
	}
	return doc, times, catalogMark{Serial: doc.Serial, Digest: manifestMark.Digest}, nil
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
	doc, _, _, err := s.verifyAndCheck(ctx, raw, true, nil)
	return doc, err
}

// withLastGood re-verifies the stored bytes (the two attempts ride out a
// refresh committing meanwhile, as in lastGood) and runs visit under the same
// transaction lock on the verified document, the mark the document itself
// carries (a pin can select an older digest) and the stored high-water mark.
func (s catalogStore) withLastGood(ctx context.Context, visit catalogVisitor) (*catalogDocument, catalogSigningTimes, error) {
	if _, enabled := s.policy.reference(); !enabled {
		return nil, catalogSigningTimes{}, catalogCode("catalog_disabled")
	}
	for attempt := 0; attempt < 2; attempt++ {
		state, err := s.read(ctx)
		if err != nil {
			return nil, catalogSigningTimes{}, err
		}
		if state.LastGood == nil {
			return nil, catalogSigningTimes{}, catalogCode("catalog_unavailable")
		}
		doc, times, _, err := s.verifyAndCheck(ctx, *state.LastGood, false, visit)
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
	doc, times, _, err := s.verifyAndCheck(ctx, raw, true, nil)
	return doc, times, err
}

func (s catalogStore) lastGood(ctx context.Context) (*catalogDocument, *catalogSigningTimes, error) {
	doc, times, err := s.withLastGood(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	return doc, &times, nil
}
