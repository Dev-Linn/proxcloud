package templateupdates

// catalog_recovery.go — the serial reset of design 6.3: a site that accepted
// a bad catalog with a too-high serial can go back to a verified, older
// catalog. There is no way to raise the serial by hand, only to return to a
// catalog the full policy verifies; the digest being retired is revocation-listed
// (templateCatalogRevoked) so it cannot come back through the pointer, a pin
// or a mirror. The action is audited with the old and the new serial and digest.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// The operator confirms the stored high-water mark, not a possibly older
// active pin. The target serial is deliberately absent: it comes only from
// the verified bytes of the target digest.
type catalogRecovery struct {
	Highest       catalogMark
	ConfirmSerial string
	TargetDigest  string
	Reason        string
}

// The revocation record IS the recovery record, keyed by the retired digest:
// insert-only, so a second reset cannot rewrite the history.
type catalogRecoveryEvent struct {
	Action string      `json:"action"`
	Actor  string      `json:"actor"`
	At     time.Time   `json:"at"`
	Reason string      `json:"reason"`
	Before catalogMark `json:"before"`
	After  catalogMark `json:"after"`
}

func (q catalogRecovery) validate(p catalogPolicy, actor string) error {
	if _, ok := p.reference(); !ok {
		return errors.New("catalog_disabled")
	}
	if _, ok := catalogStamp(q.Highest.Serial); !ok || q.ConfirmSerial != q.Highest.Serial || !digestRE.MatchString(q.Highest.Digest) {
		return errors.New("catalog_confirmation_required")
	}
	if !digestRE.MatchString(q.TargetDigest) || q.TargetDigest == q.Highest.Digest {
		return errors.New("catalog_invalid_recovery_target")
	}
	if p.mode == catalogPinned && p.pin != q.TargetDigest {
		return errors.New("catalog_pin_mismatch")
	}
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(q.Reason) == "" || len(q.Reason) > 512 || !utf8.ValidString(q.Reason) || strings.IndexFunc(q.Reason, unicode.IsControl) >= 0 {
		return errors.New("catalog_invalid_recovery_request")
	}
	return nil
}

// The admin adapter authorizes the caller before fetching. This operation
// never resolves the mutable pointer and never joins an ordinary refresh: it
// fetches exactly the immutable digest the operator named. An air-gapped site
// that cannot reach the registry supplies the target's bytes instead (the
// uploaded branch of ResetCatalogSerial): the same full policy except the
// downgrade rule.
func (r *CatalogReader) recoverSerial(ctx context.Context, actor string, q catalogRecovery) (*catalogRecoveryEvent, error) {
	if err := q.validate(r.store.policy, actor); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, time.Minute)
	raw, err := r.registry.fetch(fetchCtx, q.TargetDigest)
	cancel()
	if err != nil {
		return nil, err
	}
	// A fetched target's origin is the registry: it clears the stored upload
	// proof, like every other registry acceptance.
	return r.store.resetSerial(ctx, actor, q, raw, false)
}

// The full policy of 6.2 and this section, except the downgrade refusal on a
// strictly lower, otherwise valid target — that is the point of the reset.
// upload says where the target came from (true: the operator
// supplied its bytes, so the stored proof LastUpload marks the reset itself
// as an upload of the new last-good; upload=false: fetched from the
// registry, which clears any earlier upload proof), so GET catalog reports
// the source the stored last-good really came from.
func (s catalogStore) resetSerial(ctx context.Context, actor string, q catalogRecovery, raw catalogBytes, upload bool) (*catalogRecoveryEvent, error) {
	if err := q.validate(s.policy, actor); err != nil {
		return nil, err
	}
	// The audit of a refusal of the target: one FAILURE
	// template_catalog.serial_reset event with the actor, the code, where the
	// target came from and the candidate's manifest digest (serial once
	// verified). A site that cannot be reached cannot be audited.
	source := "registry"
	if upload {
		source = "uploaded"
	}
	doc, times, candidate, err := s.verifyCandidate(ctx, raw)
	refuse := func(err error) (*catalogRecoveryEvent, error) {
		s.auditRefusal(ctx, catalogResetAction, source, actor, err, candidate)
		return nil, err
	}
	if err != nil {
		return refuse(err)
	}
	if candidate.Digest != q.TargetDigest {
		return refuse(errors.New("catalog_digest_mismatch"))
	}
	var event catalogRecoveryEvent
	err = s.db.WithTx(ctx, func(tc context.Context) error {
		if err := s.db.LockXact(tc, catalogLock); err != nil {
			return err
		}
		if err := s.checkNotRevoked(tc, candidate.Digest); err != nil {
			return err
		}
		state, err := s.read(tc)
		if err != nil {
			return err
		}
		// A refresh may have committed while the target was fetched offline.
		if state.Highest != q.Highest || state.LastGood == nil {
			return errCatalogChanged
		}
		// The full policy of 6.3 minus the downgrade refusal (that is the
		// point of the reset). The serial bound is re-checked here against the
		// target's own verified bytes, never the portal clock.
		if _, err := s.policy.nextMark(state.Highest, candidate, times); err != nil && !errors.Is(err, errCatalogDowngrade) {
			return err
		}
		// A valid older pin normally keeps the higher mark. An explicit,
		// confirmed reset is the only operation allowed to retire that mark.
		if candidate.Serial >= state.Highest.Serial {
			return errors.New("catalog_invalid_recovery_target")
		}
		event = catalogRecoveryEvent{Action: "template_catalog.serial_reset", Actor: actor, At: time.Now().UTC(),
			Reason: strings.TrimSpace(q.Reason), Before: state.Highest, After: candidate}
		if _, err := s.db.C(catalogRevokedCollection).InsertOne(tc, struct {
			ID string `json:"id"`
			catalogRecoveryEvent
		}{state.Highest.Digest, event}); err != nil {
			return err
		}
		state.Highest, state.LastGood = candidate, &raw
		// The origin of the stored last-good follows the reset like every
		// other acceptance (finding 4): an uploaded target is an upload again
		// (the proof names this reset's actor and time), a fetched one is a
		// registry acceptance and clears any earlier upload proof.
		if upload {
			state.LastUpload = &catalogUploadMarkDoc{Actor: actor, At: time.Now().UTC().Format(time.RFC3339)}
		} else {
			state.LastUpload = nil
		}
		// The display baselines and their audit follow the reset like every
		// other acceptance (a rollback target can rename an approved entry
		// back: that is a new display change and gets its own event).
		if err := s.saveCatalog(tc, state, raw, doc); err != nil {
			return err
		}
		return s.auditRecovery(tc, event)
	})
	if err != nil {
		return refuse(err)
	}
	return &event, nil
}

// CatalogRecoveryMark identifies the stored high-water mark an operator
// confirms. It is never the requested target; only verification sets that.
type CatalogRecoveryMark struct {
	Serial string `json:"serial"`
	Digest string `json:"digest"`
}

type CatalogResetRequest struct {
	Highest       CatalogRecoveryMark `json:"highest"`
	ConfirmSerial string              `json:"confirmSerial"`
	Digest        string              `json:"digest"`
	Reason        string              `json:"reason"`
	// DocumentB64, ManifestB64 and BundleB64 (base64, standard alphabet)
	// supply the target catalog.json, its exact signed manifest.json bytes and
	// its sigstore bundle for an air-gapped site that cannot reach the
	// registry (design 6.3, v0.15.3). When present, the reset verifies exactly
	// these bytes — never a fetch — and Digest must be the digest of the
	// uploaded manifest; when absent, the reset behaves as before.
	DocumentB64 string `json:"catalog,omitempty"`
	ManifestB64 string `json:"manifest,omitempty"`
	BundleB64   string `json:"bundle,omitempty"`
}

// ResetCatalogSerial fetches only the explicitly selected immutable digest.
// A stale dialog is refused before the fetch and again at commit under the
// transaction lock, so an intervening refresh cannot retire the wrong digest.
// With an uploaded target (catalog/manifest/bundle) nothing is fetched.
func (s *Service) ResetCatalogSerial(ctx context.Context, actor string, req CatalogResetRequest) (CatalogRecoveryMark, error) {
	var empty CatalogRecoveryMark
	r := s.Catalog
	if r == nil {
		return empty, catalogDisabledError()
	}
	q := catalogRecovery{Highest: catalogMark(req.Highest), ConfirmSerial: req.ConfirmSerial, TargetDigest: req.Digest, Reason: req.Reason}
	if err := q.validate(r.store.policy, actor); err != nil {
		switch err.Error() {
		case "catalog_disabled":
			return empty, catalogDisabledError()
		case "catalog_pin_mismatch":
			return empty, lcErr(http.StatusConflict, "catalog_pin_mismatch", "The target must match the configured catalog pin.")
		default:
			// The remaining validation codes (catalog_confirmation_required,
			// catalog_invalid_recovery_target, catalog_invalid_recovery_request)
			// keep their own fixed code, as the pre-service route always answered.
			return empty, lcErr(http.StatusBadRequest, err.Error(), "Confirm the stored serial, supply a different target digest and give a reason.")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	state, err := r.store.read(ctx)
	if err != nil {
		return empty, resetError(err)
	}
	if state.LastGood == nil || state.Highest != q.Highest {
		return empty, resetError(errCatalogChanged)
	}
	var event *catalogRecoveryEvent
	if req.DocumentB64 != "" || req.ManifestB64 != "" || req.BundleB64 != "" {
		// These refusals come before the store: audited here, the same event.
		refused := func(code, msg string, m catalogMark) (CatalogRecoveryMark, error) {
			r.store.auditRefusal(ctx, catalogResetAction, "uploaded", actor, errors.New(code), m)
			return empty, lcErr(http.StatusBadRequest, code, msg)
		}
		if req.DocumentB64 == "" || req.ManifestB64 == "" || req.BundleB64 == "" {
			return refused("catalog_invalid_upload", "An uploaded target needs the catalog.json, the manifest.json and the bundle.", catalogMark{})
		}
		raw, err := catalogUploadRequest{DocumentB64: req.DocumentB64, ManifestB64: req.ManifestB64, BundleB64: req.BundleB64}.bytes()
		if err != nil {
			return refused("catalog_invalid_upload", "The uploaded target is not bounded catalog.json, manifest.json and bundle bytes.", catalogMark{})
		}
		if d := catalogDigest(raw.Manifest); d != q.TargetDigest {
			return refused("catalog_digest_mismatch", "The uploaded target does not hash to the named digest.", catalogMark{Digest: d})
		}
		if event, err = r.store.resetSerial(ctx, actor, q, raw, true); err != nil {
			return empty, resetError(err)
		}
	} else if event, err = r.recoverSerial(ctx, actor, q); err != nil {
		return empty, resetError(err)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return CatalogRecoveryMark(event.After), nil
}

// resetError layers the serial-reset-only codes on the shared mapping
// (catalogRefusalError): the confirmation mismatch, the stale state and the
// reset's own request validation are 409/400 of this route; every code a
// verifier, the policy or an upload can refuse is exactly what the upload
// route answers; an unexpected failure (a driver detail, a fetch failure)
// answers 503 catalog_check_failed and nothing more.
func resetError(err error) error {
	switch err.Error() {
	case "catalog_state_changed":
		return lcErr(http.StatusConflict, "catalog_state_changed", "The stored catalog changed. Reload its status and confirm the current serial.")
	case "catalog_invalid_recovery_target":
		return lcErr(http.StatusConflict, "catalog_invalid_recovery_target", "The verified target must have an older serial.")
	case "fixture verification failed": // never true in production; the test verifier's refusal
		return lcErr(http.StatusConflict, "catalog_check_failed", "The selected catalog did not pass verification.")
	}
	return catalogRefusalError(err)
}

func (s catalogStore) auditRecovery(ctx context.Context, event catalogRecoveryEvent) error {
	ev := audit.AdminEvent(event.Actor, event.Actor)
	ev.EventContext = audit.ContextPlatform
	ev.Action = event.Action
	ev.ResourceType = "TEMPLATE_CATALOG"
	ev.ResourceID = catalogRow
	ev.Outcome = audit.OutcomeSuccess
	ev.ResourceMetadata = map[string]any{"reason": event.Reason, "revokedDigest": event.Before.Digest}
	ev.Changes = audit.DiffSnapshots(map[string]any{"serial": event.Before.Serial, "digest": event.Before.Digest},
		map[string]any{"serial": event.After.Serial, "digest": event.After.Digest})
	return audit.NewRepo(s.db).Insert(ctx, ev)
}
