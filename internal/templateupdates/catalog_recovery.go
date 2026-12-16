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
// fetches exactly the immutable digest the operator named.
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
	return r.store.resetSerial(ctx, actor, q, raw)
}

// The full policy of 6.2 and this section, except the downgrade refusal on a
// strictly lower, otherwise valid target — that is the point of the reset.
func (s catalogStore) resetSerial(ctx context.Context, actor string, q catalogRecovery, raw catalogBytes) (*catalogRecoveryEvent, error) {
	if err := q.validate(s.policy, actor); err != nil {
		return nil, err
	}
	doc, times, target, err := s.verifyCandidate(ctx, raw)
	if err != nil {
		return nil, err
	}
	if target.Digest != q.TargetDigest {
		return nil, errors.New("catalog_digest_mismatch")
	}
	var event catalogRecoveryEvent
	err = s.db.WithTx(ctx, func(tc context.Context) error {
		if err := s.db.LockXact(tc, catalogLock); err != nil {
			return err
		}
		if err := s.checkNotRevoked(tc, target.Digest); err != nil {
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
		if _, err := s.policy.nextMark(state.Highest, target, times); err != nil && !errors.Is(err, errCatalogDowngrade) {
			return err
		}
		// A valid older pin normally keeps the higher mark. An explicit,
		// confirmed reset is the only operation allowed to retire that mark.
		if target.Serial >= state.Highest.Serial {
			return errors.New("catalog_invalid_recovery_target")
		}
		event = catalogRecoveryEvent{Action: "template_catalog.serial_reset", Actor: actor, At: time.Now().UTC(),
			Reason: strings.TrimSpace(q.Reason), Before: state.Highest, After: target}
		if _, err := s.db.C(catalogRevokedCollection).InsertOne(tc, struct {
			ID string `json:"id"`
			catalogRecoveryEvent
		}{state.Highest.Digest, event}); err != nil {
			return err
		}
		state.Highest, state.LastGood = target, &raw
		// The display baselines and their audit follow the reset like every
		// other acceptance (a rollback target can rename an approved entry
		// back: that is a new display change and gets its own event).
		if err := s.saveCatalog(tc, state, raw, doc); err != nil {
			return err
		}
		return s.auditRecovery(tc, event)
	})
	if err != nil {
		return nil, err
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
}

// ResetCatalogSerial fetches only the explicitly selected immutable digest.
// A stale dialog is refused before the fetch and again at commit under the
// transaction lock, so an intervening refresh cannot retire the wrong digest.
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
	event, err := r.recoverSerial(ctx, actor, q)
	if err != nil {
		return empty, resetError(err)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return CatalogRecoveryMark(event.After), nil
}

// resetError keeps the codes fixed: an unexpected failure (a driver detail, a
// fetch failure) answers 503 catalog_check_failed and nothing more.
func resetError(err error) error {
	switch err.Error() {
	case "catalog_state_changed":
		return lcErr(http.StatusConflict, "catalog_state_changed", "The stored catalog changed. Reload its status and confirm the current serial.")
	case "catalog_invalid_recovery_target":
		return lcErr(http.StatusConflict, "catalog_invalid_recovery_target", "The verified target must have an older serial.")
	}
	code := err.Error()
	switch code {
	case "fixture verification failed": // never true in production; the test verifier's refusal
		return lcErr(http.StatusConflict, "catalog_check_failed", "The selected catalog did not pass verification.")
	case "catalog_revoked_locally", "catalog_below_floor", "catalog_serial_future", "catalog_serial_stale", "catalog_missing_signing_time",
		"catalog_invalid_signing_time", "catalog_pin_mismatch", "catalog_equivocation", "catalog_digest_mismatch":
		return lcErr(http.StatusConflict, code, "The selected catalog did not pass verification or the site's catalog policy.")
	}
	// A fetch failure, a verification failure or anything unexpected: the
	// code stays fixed and no internal text reaches the operator.
	return lcErr(http.StatusServiceUnavailable, "catalog_check_failed", "Could not confirm catalog recovery. Reload the catalog status before trying again.")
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
