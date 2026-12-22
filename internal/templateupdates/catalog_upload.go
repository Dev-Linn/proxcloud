package templateupdates

// catalog_upload.go — the air-gapped upload of design 6.5 (v0.15.3): an admin
// posts the three catalog artifact files — catalog.json, the exact signed
// manifest.json bytes and the sigstore bundle.json bytes; they are verified
// OFFLINE with the embedded trusted root (no TUF refresh, no registry request
// at all) and accepted through the exact fetch path (store.upload), so
// approvals, withdrawals, the display audit and the refusal audit behave
// exactly as for a fetched catalog. The source is reported as "uploaded" on
// GET catalog.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// CatalogUploadRequest is the admin upload body: the catalog.json bytes, the
// exact manifest.json bytes (what `oras manifest fetch <repo>@<digest>` of
// the same digest prints) and the sigstore bundle.json bytes, each base64
// (standard alphabet, padding).
type CatalogUploadRequest struct {
	DocumentB64 string `json:"catalog"`
	ManifestB64 string `json:"manifest"`
	BundleB64   string `json:"bundle"`
}

// CatalogUploadResult reports what was accepted.
type CatalogUploadResult struct {
	Serial string `json:"serial"`
	Digest string `json:"digest"`
}

// UploadCatalog verifies and accepts an uploaded candidate (design 6.5). It
// never fetches: the offline half is the same verifyCandidate the fetch path
// runs, and the accept is one transaction under the catalog lock. The full
// policy applies, including the pin rule ("pinned" accepts only the
// configured pin; moving a pinned site is the serial reset's job); in "off"
// mode there is no reader and the endpoint is inert. The upload's proof
// lives in the stored state (lastUpload) and the audit event; GET catalog
// reports the source as "uploaded" while no accepted registry read has
// superseded it — the response does not read the status back, so the endpoint
// stays a pure write even on an air-gapped site whose registry is
// unreachable.
func (s *Service) UploadCatalog(ctx context.Context, actor string, req CatalogUploadRequest) (CatalogUploadResult, error) {
	var empty CatalogUploadResult
	r := s.Catalog
	if r == nil {
		return empty, catalogDisabledError()
	}
	if _, enabled := r.store.policy.reference(); !enabled {
		return empty, catalogDisabledError()
	}
	if strings.TrimSpace(actor) == "" {
		return empty, lcErr(http.StatusBadRequest, "catalog_invalid_choice", "Supply the catalog.json, manifest.json and bundle.json bytes to upload.")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	mark, _, err := r.store.upload(ctx, actor, catalogUploadRequest{DocumentB64: req.DocumentB64, ManifestB64: req.ManifestB64, BundleB64: req.BundleB64})
	if err != nil {
		// A refusal of the candidate is audited as one FAILURE operator event
		// of this same action (the store writes it; nothing here to record).
		return empty, catalogRefusalError(err)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return CatalogUploadResult{Serial: mark.Serial, Digest: mark.Digest}, nil
}

// catalogRefusalError maps one refusal of the upload or the serial-reset
// route (both take the same candidate and can meet the same code) to its
// fixed status and code: 400 for a malformed body/upload field, 409 for any
// policy or verification refusal of the candidate, 503 catalog_check_failed
// only when the site cannot answer (database, registry or verifier
// unavailable). The table is the single one for both routes; the
// serial-reset-only codes (the confirmation mismatch, catalog_state_changed,
// catalog_invalid_recovery_target, the reset's request validation) layer on
// top in resetError. A code outside the table and an error without a code keep
// the fixed 503; no internal text reaches the operator, the cause is logged.
func catalogRefusalError(err error) error {
	switch code := string(catalogCodeOf(err)); code {
	// The store's own words for a malformed upload; the routes phrase them
	// for their endpoint.
	case "catalog_invalid_upload", "catalog_invalid_size", "catalog_invalid_manifest":
		return lcErr(http.StatusBadRequest, code, "The uploaded catalog.json, manifest.json and bundle.json are malformed or out of bounds.")
	case "catalog_revoked_locally", "catalog_below_floor", "catalog_serial_future", "catalog_serial_stale", "catalog_missing_signing_time",
		"catalog_invalid_signing_time", "catalog_pin_mismatch", "catalog_equivocation", "catalog_downgrade", "catalog_invalid_bundle",
		"catalog_signature_invalid", "catalog_wrong_identity", "catalog_document_mismatch", "catalog_invalid_statement",
		"catalog_subject_mismatch", "catalog_source_mismatch", "catalog_rerun", "catalog_wrong_workflow", "catalog_digest_mismatch",
		"catalog_invalid_document", "catalog_invalid_candidate", "catalog_invalid_serial", "catalog_invalid_reference":
		logRefusalCause(code, err)
		return lcErr(http.StatusConflict, code, "The catalog did not pass verification or the site's catalog policy.")
	}
	logRefusalCause("catalog_check_failed", err)
	return lcErr(http.StatusServiceUnavailable, "catalog_check_failed", "Could not verify the catalog. Reload the catalog status before trying again.")
}

// auditUpload keeps the operator event in the same transaction as the
// acceptance (like the entry decisions and the serial reset): action
// template_catalog.uploaded, resource TEMPLATE_CATALOG, with the actor, the
// before/after marks and the manifest digest of the accepted bytes.
func (s catalogStore) auditUpload(ctx context.Context, actor string, before, after catalogMark) error {
	return s.writeCatalogAudit(ctx, catalogUploadAction, actor, audit.OutcomeSuccess, "", map[string]any{"source": "uploaded"},
		map[string]any{"serial": before.Serial, "digest": before.Digest},
		map[string]any{"serial": after.Serial, "digest": after.Digest})
}

// Operator actions whose refusal is audited by auditRefusal.
const (
	catalogUploadAction = "template_catalog.uploaded"
	catalogResetAction  = "template_catalog.serial_reset"
)

// auditRefusal writes the refusal of an upload (action
// template_catalog.uploaded) or of a serial reset (template_catalog.
// serial_reset, source "uploaded" or "registry" by where the target came
// from) as one FAILURE operator event, so the audit names the real actor and
// the fixed refusal code — not a system event — with the candidate's manifest
// digest once the manifest was read and its serial once the document was
// parsed (empty otherwise). Only fixed values are recorded: never the
// uploaded bytes, never internal error text. Best effort like every other
// audit write; its error is never returned to the caller. An equivocation or a
// downgrade also carries alert, like the event of a refused refresh, and raises
// the alarm of GET catalog.
func (s catalogStore) auditRefusal(ctx context.Context, action, source, actor string, err error, candidate catalogMark) {
	if err == nil || errors.Is(err, errCatalogStoreUnavailable) {
		return // a site that cannot be reached cannot be audited either
	}
	code := catalogRefusal(err)
	meta := map[string]any{"source": source, "code": code}
	if alert := catalogAlert(err); alert != "" {
		meta["alert"] = alert
		if err := s.raiseAlarm(ctx, alert, actor, candidate); err != nil {
			slog.Warn("vm catalog: the tamper alarm of a refused candidate was not stored", "alert", alert, "err", err)
		}
	}
	after := map[string]any{}
	if candidate.Serial != "" {
		after["serial"] = candidate.Serial
	}
	if candidate.Digest != "" {
		after["digest"] = candidate.Digest
	}
	_ = s.writeCatalogAudit(ctx, action, actor, audit.OutcomeFailure, code,
		meta, nil, after)
}

// raiseAlarm stores the refused candidate next to the catalog it conflicts
// with, for the alert of GET catalog. Only a correctly signed candidate gets
// here (the serial policy runs after the verification), so a made-up file
// cannot raise it. An acceptance that answers it clears it: an upload, a serial
// reset, or a registry read that moves the stored mark.
func (s catalogStore) raiseAlarm(ctx context.Context, code, actor string, candidate catalogMark) error {
	return s.db.WithTx(ctx, func(tc context.Context) error {
		if err := s.db.LockXact(tc, catalogLock); err != nil {
			return err
		}
		state, err := s.read(tc)
		if err != nil {
			return err
		}
		state.RefusedCandidate = &CatalogRefusedCandidate{Code: code, Serial: candidate.Serial, Digest: candidate.Digest,
			Actor: actor, At: time.Now().UTC().Format(time.RFC3339)}
		return s.db.C(catalogCollection).Upsert(tc, catalogRow, state)
	})
}

// writeCatalogAudit is the one shape both acceptance events of this action
// (auditUpload) and refusal events (auditRefusal) share: an admin event,
// platform context, TEMPLATE_CATALOG/v1.
func (s catalogStore) writeCatalogAudit(ctx context.Context, action, actor, outcome, code string, meta map[string]any, beforeSnap, afterSnap map[string]any) error {
	ev := audit.AdminEvent(actor, actor)
	ev.EventContext = audit.ContextPlatform
	ev.Action = action
	ev.ResourceType = "TEMPLATE_CATALOG"
	ev.ResourceID = catalogRow
	ev.Outcome = outcome
	if code != "" {
		ev.ErrorMessage = code
	}
	ev.ResourceMetadata = meta
	ev.Changes = audit.DiffSnapshots(beforeSnap, afterSnap)
	return audit.NewRepo(s.db).Insert(ctx, ev)
}
