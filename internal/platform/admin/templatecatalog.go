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

func (h *Handler) templateUpdatesCatalogSerialReset(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, templateUpdatesManagePerm) || !h.templateUpdatesReady(w) {
		return
	}
	var req templateupdates.CatalogResetRequest
	if !decodeStrictBody(w, r, &req) {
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
