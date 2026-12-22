// Package adminapi serves the PUBLIC Admin API (the /admin-api/v1 surface): a
// machine-to-machine API authenticated by AWS SigV4 (hmac_keys, pkg/auth/sigv4.go) or an
// OIDC bearer from the dedicated admin-api realm (issuer + azp must match cfg.Auth.AdminAPI).
//
// Envelope contract (snake_case field naming, omit null fields): entities `{"data":{...}}`,
// lists `{"data":[...],"next_marker"?}`, errors `{"error":{"code","message"}}`. Pagination is
// keyset: `marker` = first _id of the next page (_id >= marker), `limit` 1..500 default 50
// (fetch limit+1; the extra row's id becomes next_marker). Any unexpected runtime error maps
// to 400 via badRequest.
package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const (
	defaultPageLimit = 50  // default page size
	maxPageLimit     = 500 // max page size
)

type Handler struct {
	db          *pgdoc.DB
	orgs        *org.Repo
	users       *user.Repo
	es          *externalservice.Service
	audit       *audit.Service
	apiIssuer   string // cfg.Auth.AdminAPI — the OIDC alternative to SigV4
	apiClientID string
	activation  *billing.ActivationService // bp activate/suspend/resume (nil → 501 when not wired)
	// bootstrapProject provisions a project onto the platform providers + ENABLED (no
	// per-spec service selection, no per-user cloud grants). nil → 501 when not wired.
	bootstrapProject func(ctx context.Context, projectID string) error
	// deleteProject hands a project to the deletion job (project.Service.DeleteNowIdempotent): accepted is false when it was
	// there already. nil → 501 when not wired.
	deleteProject func(ctx context.Context, projectID string) (p *project.Project, accepted bool, err error)
	keycloak      identityAccounts // nil = no service account for the customer realm
	// moveOrganization wraps an organization update that changes the profile it pays with
	// (project.Handler.MoveOrganizationBilling). nil → the write alone.
	moveOrganization func(ctx context.Context, orgID, profileID string, write func(ctx context.Context) error) error
}

// identityAccounts makes and removes login accounts (sso.KCAdmin).
type identityAccounts interface {
	CreateUser(ctx context.Context, email, first, last string) (id, tempPassword string, err error)
	DeleteUser(ctx context.Context, userID string) error
}

// SetKeycloak wires login accounts for users created without a sub.
func (h *Handler) SetKeycloak(k identityAccounts) { h.keycloak = k }

// SetOrganizationMove wires what a change of an organization's billing profile goes through.
func (h *Handler) SetOrganizationMove(f func(ctx context.Context, orgID, profileID string, write func(ctx context.Context) error) error) {
	h.moveOrganization = f
}

// SetActivation wires the billing ActivationService.
func (h *Handler) SetActivation(a *billing.ActivationService) { h.activation = a }

// SetBootstrapProject wires the project provisioning leg.
func (h *Handler) SetBootstrapProject(f func(ctx context.Context, projectID string) error) {
	h.bootstrapProject = f
}

// SetDeleteProject wires the project deletion leg.
func (h *Handler) SetDeleteProject(f func(ctx context.Context, projectID string) (*project.Project, bool, error)) {
	h.deleteProject = f
}

func NewHandler(db *pgdoc.DB, orgs *org.Repo, users *user.Repo, es *externalservice.Service, a *audit.Service, apiIssuer, apiClientID string) *Handler {
	return &Handler{db: db, orgs: orgs, users: users, es: es, audit: a, apiIssuer: apiIssuer, apiClientID: apiClientID}
}

// Routes registers the /admin-api/v1 surface behind the gate.
func (h *Handler) Routes(r chi.Router) {
	r.Use(h.gate)
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) { apiNotFound(w) })
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		// chi gives a handler of our own no list of the methods the path has: ask the routes, for each method they use
		// (TestMethodNotAllowedNamesTheRouteTablesMethods fails when a route uses another).
		path := chi.RouteContext(req.Context()).RoutePath
		for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
			if r.Match(chi.NewRouteContext(), m, path) {
				w.Header().Add("Allow", m)
			}
		}
		methodNotAllowed(w)
	})
	h.routeUsers(r)
	h.routeOrganizations(r)
	h.routeBillingProfiles(r)
	h.routeProjects(r)
	h.routeBills(r)
	h.routeAccountCredits(r)
	h.routeServiceProviders(r)
}

// gate authorizes /admin-api/v1: a SigV4-authenticated request passes; a bearer passes only
// when it comes from the admin-api realm (issuer) with the admin-api client (azp set by the
// OIDC provider). Everything else → 403.
func (h *Handler) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := httpx.RC(r.Context())
		switch {
		case rc == nil:
			w.WriteHeader(http.StatusForbidden)
		case rc.SigV4KeyID != "":
			next.ServeHTTP(w, r)
		case h.apiIssuer != "" && rc.Issuer == h.apiIssuer && rc.Azp == h.apiClientID:
			next.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
}

// actorEvent presets the ADMIN_AREA audit event for the calling credential (the SigV4 key id
// or the bearer sub is the actor).
func (h *Handler) actorEvent(r *http.Request) audit.AuditEvent {
	rc := httpx.RC(r.Context())
	actor := "admin-api"
	if rc != nil && rc.SigV4KeyID != "" {
		actor = rc.SigV4KeyID
	} else if rc != nil && rc.Sub != "" {
		actor = rc.Sub
	}
	return audit.AdminEvent(actor, "Admin API")
}

// logAdmin emits a PLATFORM admin event (best-effort).
func (h *Handler) logAdmin(r *http.Request, action, resourceType, resourceID, displayName string) {
	if h.audit == nil {
		return
	}
	ev := h.actorEvent(r)
	ev.EventContext = audit.ContextPlatform
	ev.Action = action
	ev.ResourceType = resourceType
	ev.ResourceID = resourceID
	ev.ResourceDisplayName = displayName
	ev.Outcome = audit.OutcomeSuccess
	h.audit.LogAsync(ev)
}

// ── envelopes (snake_case, omit null) ──────────────────────────────────────────────────────────

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeEntity(w http.ResponseWriter, v any) {
	writeJSON(w, http.StatusOK, map[string]any{"data": v})
}

func writeCreated(w http.ResponseWriter, v any) {
	writeJSON(w, http.StatusCreated, map[string]any{"data": v})
}

func writeList[T any](w http.ResponseWriter, items []T, nextMarker string) {
	body := map[string]any{"data": items}
	if nextMarker != "" {
		body["next_marker"] = nextMarker
	}
	writeJSON(w, http.StatusOK, body)
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": errorBody{Code: code, Message: message}})
}

// Error response presets.
func apiNotFound(w http.ResponseWriter)              { writeErr(w, 404, "NOT_FOUND", "Not Found") }
func apiNotFoundMsg(w http.ResponseWriter, m string) { writeErr(w, 404, "NOT_FOUND", m) }
func badRequest(w http.ResponseWriter, m string)     { writeErr(w, 400, "BAD_REQUEST", m) }
func conflict(w http.ResponseWriter, m string)       { writeErr(w, 409, "CONFLICT", m) }
func methodNotAllowed(w http.ResponseWriter) {
	writeErr(w, 405, "METHOD_NOT_ALLOWED", "Method Not Allowed")
}

// refused writes err when it is a refusal of a platform service (an httpx.HTTPError) in this API's shape, the status's
// name as the code, and reports whether it did.
func refused(w http.ResponseWriter, err error) bool {
	he := (*httpx.HTTPError)(nil)
	if !errors.As(err, &he) {
		return false
	}
	writeErr(w, he.Status, strings.ToUpper(strings.ReplaceAll(http.StatusText(he.Status), " ", "_")), he.Msg)
	return true
}

// failed answers an unexpected failure with the package's 400, logged and not echoed: the database's words are no
// help to the caller.
func failed(w http.ResponseWriter, err error, m string) {
	slog.Error("admin api: "+m, "err", err, "reqid", w.Header().Get(httpx.RequestIDHeader))
	badRequest(w, m)
}

// seam marks paths whose side effect drives live cloud/orchestration subsystems that
// are not wired here.
func seam(w http.ResponseWriter, m string) {
	writeErr(w, http.StatusNotImplemented, "NOT_IMPLEMENTED", m)
}

// ── pagination (ApiUtils) ─────────────────────────────────────────────────────────────────────

type listReq struct {
	Marker string
	Limit  int
}

// listParams parses the paging query params: limit defaults 50 (also when <=0); a NON-numeric
// limit → 400; >500 → the validation error message.
func listParams(w http.ResponseWriter, r *http.Request) (listReq, bool) {
	req := listReq{Marker: r.URL.Query().Get("marker"), Limit: defaultPageLimit}
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			badRequest(w, `For input string: "`+s+`"`)
			return req, false
		}
		if n > 0 {
			req.Limit = n
		}
	}
	if req.Limit > maxPageLimit {
		badRequest(w, "page limit can't exceed 500")
		return req, false
	}
	return req, true
}

// markerFilter applies the keyset cursor (_id >= marker), in addition to any _id condition f already has.
func markerFilter(f pgdoc.M, marker string) pgdoc.M {
	if marker == "" {
		return f
	}
	if _, ok := f["_id"]; ok {
		return pgdoc.M{"$and": []pgdoc.M{f, {"_id": pgdoc.M{"$gte": marker}}}}
	}
	f["_id"] = pgdoc.M{"$gte": marker}
	return f
}

// findPage runs the keyset find (sorted by _id — the explicit sort keeps the cursor stable)
// fetching limit+1 rows.
func findPage[T any](ctx context.Context, col *pgdoc.Store, filter pgdoc.M, req listReq) ([]T, error) {
	var out []T
	err := col.Find(ctx, markerFilter(filter, req.Marker), &out,
		pgdoc.Sort(pgdoc.Asc("_id")), pgdoc.Limit(int64(req.Limit+1)))
	if err != nil {
		return nil, err
	}
	return out, nil
}

// pageOut trims the +1 row into next_marker.
func pageOut[T any](req listReq, items []T, idOf func(T) string) ([]T, string) {
	if items == nil {
		items = []T{}
	}
	if req.Limit > 0 && len(items) > req.Limit {
		last := items[len(items)-1]
		return items[:len(items)-1], idOf(last)
	}
	return items, ""
}

// decodeBody JSON-decodes the request body (bad JSON → 400).
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		badRequest(w, "Malformed request body")
		return false
	}
	return true
}

func newID() string { return pgdoc.NewID() }

func nowUTC() time.Time { return time.Now().UTC() }
