package admin

// templatecatalog.go — the approval actions of the signed VM catalog
// (docs/template-updates.md §2a, design section 7): approve / reject / reset of
// one entry and the serial reset of §6.3. All are admin:service:manage. Each
// service action commits its own operator audit event (with the trust hash,
// the serial and the actor) inside the same transaction as the state it
// reports, so the generic middleware row is suppressed (audit.NoEvent) rather
// than recorded twice.

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func (h *Handler) templateUpdatesCatalogDecision(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.require(w, r, templateUpdatesManagePerm) || !h.templateUpdatesReady(w) {
			return
		}
		var req templateupdates.CatalogDecisionRequest
		if !decodeStrictBody(w, r, &req) {
			return
		}
		result, err := h.templateUpdates.DecideCatalogEntry(r.Context(), h.actor(r), chi.URLParam(r, "package"), action, req)
		if err != nil {
			templateUpdatesErr(w, err)
			return
		}
		audit.NoEvent(r.Context()) // the entry_ event already committed with the decision
		httpx.OK(w, result)
	}
}

// templateUpdatesCatalogUploadMaxBody bounds one air-gapped artifact-body
// JSON (the upload and the serial reset's uploaded target share it): exactly
// the three bounded fields (256 KiB catalog, 64 KiB manifest, 64 KiB bundle)
// as padded base64, plus 32 KiB for the rest: the JSON around them, the
// reset's own fields and the line breaks `base64` puts after every 76
// characters (the service bounds each field again after decoding).
const templateUpdatesCatalogUploadMaxBody = 4*((256<<10+2)/3+2*((64<<10+2)/3)) + 32<<10

func (h *Handler) templateUpdatesCatalogSerialReset(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, templateUpdatesManagePerm) || !h.templateUpdatesReady(w) {
		return
	}
	// The request can carry the uploaded target (catalog/manifest/bundle,
	// base64) for an air-gapped site, like the upload body: the strict 8 KiB
	// body would refuse exactly the sites this exists for.
	var req templateupdates.CatalogResetRequest
	if !decodeStrictLimited(w, r, &req, templateUpdatesCatalogUploadMaxBody) {
		return
	}
	result, err := h.templateUpdates.ResetCatalogSerial(r.Context(), h.actor(r), req)
	if err != nil {
		templateUpdatesErr(w, err)
		return
	}
	audit.NoEvent(r.Context()) // the serial_reset event already committed with the reset
	httpx.OK(w, result)
}

// templateUpdatesCatalogUpload is the air-gapped upload (design 6.5, v0.15.3):
// the catalog.json, manifest.json and bundle.json bytes, base64, in one JSON
// body bounded to the three byte limits after decoding (plus the base64
// overhead). Verification is offline; the service commits its own operator
// audit event with the acceptance, so the generic row is suppressed.
func (h *Handler) templateUpdatesCatalogUpload(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, templateUpdatesManagePerm) || !h.templateUpdatesReady(w) {
		return
	}
	var req templateupdates.CatalogUploadRequest
	if !decodeStrictLimited(w, r, &req, templateUpdatesCatalogUploadMaxBody) {
		return
	}
	result, err := h.templateUpdates.UploadCatalog(r.Context(), h.actor(r), req)
	if err != nil {
		templateUpdatesErr(w, err)
		return
	}
	audit.NoEvent(r.Context()) // the uploaded event already committed with the acceptance
	httpx.OK(w, result)
}
