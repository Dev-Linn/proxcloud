package admin

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/updatecheck"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// updatecheck.go serves the daily update check (docs/update-check.md): the exact request, the newest version and the
// switch. The switch is no field of the platform configuration, whose PUT replaces the document: a client that does not
// know the field would turn the check back on.

// SetUpdateCheck wires the update check, also while the API already serves. Until then its routes answer 503.
func (h *Handler) SetUpdateCheck(c *updatecheck.Checker) { h.updateCheck.Store(c) }

func (h *Handler) routeUpdateCheck(r chi.Router) {
	r.Get("/update-check", h.updateCheckGet)
	r.Put("/update-check", h.updateCheckPut)
}

// updateCheckReady is the wired update check; nil after it answered 503.
func (h *Handler) updateCheckReady(w http.ResponseWriter) *updatecheck.Checker {
	c := h.updateCheck.Load()
	if c == nil {
		httpx.WriteError(w, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "The update check is not available"))
	}
	return c
}

func (h *Handler) updateCheckGet(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, pcfgReadPerm) {
		return
	}
	check := h.updateCheckReady(w)
	if check == nil {
		return
	}
	st, err := check.Status(r.Context())
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, st)
}

// updateCheckFixed says, per state, why the console cannot switch the check and what does.
var updateCheckFixed = map[string]string{
	updatecheck.StateEnvOff: "The update check is turned off by the deployment (PROXCLOUD_UPDATE_CHECK or DO_NOT_TRACK of the API)",
	updatecheck.StateLog:    "The update check is in log mode and sends nothing (PROXCLOUD_UPDATE_CHECK of the API)",
	updatecheck.StateNoKey:  "This build has no signing key and never asks for updates; the published images of a release do",
}

func (h *Handler) updateCheckPut(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, pcfgUpdatePerm) {
		return
	}
	check := h.updateCheckReady(w)
	if check == nil {
		return
	}
	var body struct {
		Enabled         *bool `json:"enabled"`
		NoticeDismissed *bool `json:"noticeDismissed"`
	}
	if !decodeStrictBody(w, r, &body) {
		return
	}
	if body.Enabled == nil && body.NoticeDismissed == nil {
		httpx.WriteError(w, httpx.BadRequest("enabled or noticeDismissed is required"))
		return
	}
	before, err := check.Status(r.Context())
	if httpx.WriteError(w, err) {
		return
	}
	err = check.Update(r.Context(), body.Enabled, body.NoticeDismissed)
	if errors.Is(err, updatecheck.ErrFixed) {
		err = httpx.NewError(http.StatusConflict, http.StatusConflict, updateCheckFixed[before.State])
	}
	if httpx.WriteError(w, err) {
		return
	}
	after, err := check.Status(r.Context())
	if httpx.WriteError(w, err) {
		return
	}
	// Only the two switches: the installation's id stays out of the audit log.
	snapshot := func(st updatecheck.Status) map[string]any {
		return map[string]any{"enabled": st.State == updatecheck.StateOn, "noticeDismissed": st.NoticeDismissed}
	}
	audit.RecordSnapshots(r.Context(), snapshot(before), snapshot(after))
	httpx.OK(w, after)
}
