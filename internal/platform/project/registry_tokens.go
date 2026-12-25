package project

// registry_tokens.go — tokens of the project's container registry, and the registry's token service:
//
//	GET    /api/v1/project/{id}/registry/tokens            list the project's tokens (no secrets)
//	POST   /api/v1/project/{id}/registry/tokens            make one {name, push, expiresAt?}; it is returned ONCE
//	DELETE /api/v1/project/{id}/registry/tokens/{tokenId}  revoke one, by its id
//	GET    /api/v1/internal/registry/token                 the pass for one pull or push; the login is in the Basic header
//
// A token is the password of `docker login` and good for nothing else: a personal access token there would hand a CI
// job everything its member may do. Only its SHA-256 is stored (registry_tokens, _id = hash). A member's token acts as
// that member, re-checked for every pass, so a pass (5 minutes, internal/cloud/registry) is all that is left of a
// revoked token or a lost right.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/cloud/registry"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/internal/sandboxproxy"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const (
	registryTokenPrefix = "pcr_"
	// registryFunctionUser and the function's id are the user name of a function's pull login. Its password is
	// sandboxproxy.RegistryPassword(pull key, user name), stored nowhere.
	registryFunctionUser = "fn."
)

var registryTokenRe = regexp.MustCompile(`^` + registryTokenPrefix + `[0-9a-f]{40}$`)

// SetRegistryTokens wires the registry_tokens collection (nil = the token service refuses every token).
func (h *Handler) SetRegistryTokens(s *pgdoc.Store) { h.regTokens = s }

type registryToken struct {
	ID        string `json:"id"` // sha256(token), hex
	ProjectID string `json:"projectId"`
	Kind      string `json:"kind"` // registry.KindUser, KindCluster, KindBuild
	Name      string `json:"name"`
	Hint      string `json:"hint"` // pcr_1234…abcd
	Push      bool   `json:"push"`
	// Repository, Tag and RefID are a build's: the one repository it may use, the one tag, and the attempt it belongs to.
	// ServiceID, RefID and Namespace are a cluster's: its provider, its external id there, and the namespace that has the
	// token (registry_cluster.go).
	Repository string     `json:"repository,omitempty"`
	Tag        string     `json:"tag,omitempty"`
	ServiceID  string     `json:"serviceId,omitempty"`
	RefID      string     `json:"refId,omitempty"`
	Namespace  string     `json:"namespace,omitempty"`
	Sub        string     `json:"sub,omitempty"` // the member who made a KindUser token
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

func (t *registryToken) expired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

// newRegistryToken stores t under a new secret and returns the secret. The project is read again under its row lock: one
// suspended or deleted since the caller's read gets no token, and a deletion that starts later finds the row. So is the
// cluster of a cluster's token.
func (h *Handler) newRegistryToken(ctx context.Context, t *registryToken) (string, error) {
	random, err := randomHex(20)
	if err != nil {
		return "", err
	}
	secret := registryTokenPrefix + random
	t.ID, t.Hint, t.CreatedAt = hashSandboxKey(secret), secret[:8]+"…"+secret[len(secret)-4:], time.Now().UTC()
	if err := h.regTokens.Ensure(ctx); err != nil { // a transaction makes no table on the way
		return "", err
	}
	err = h.regTokens.DB().WithTx(ctx, func(ctx context.Context) error {
		var p Project
		found, err := h.regTokens.DB().C("project").GetForUpdate(ctx, t.ProjectID, &p)
		if err != nil {
			return err
		}
		if !found {
			return httpx.NotFound(fmt.Sprintf("The project with id %s was not found. ", t.ProjectID))
		}
		if err := refuseNewUsage(&p); err != nil {
			return err
		}
		if _, err := h.registryTakesTokens(ctx, &p); err != nil {
			return err
		}
		if t.Kind == registry.KindCluster {
			_, found, err := h.regTokens.DB().C("cloudResource").FindOneForUpdate(ctx, registryTokenCluster(t), &cloud.CloudResource{})
			if err != nil {
				return err
			}
			if !found {
				return errNoSuchCluster
			}
		}
		_, err = h.regTokens.InsertOne(ctx, t)
		return err
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// IssueRegistryToken makes the login of one build attempt: it pulls and pushes one repository, writes a manifest there
// under one tag only (the pass names the tag; what stands in front of the registry has to hold it), and ends at expiresAt.
// RevokeRegistryTokens ends it sooner.
func (h *Handler) IssueRegistryToken(ctx context.Context, projectID, repository, tag string, expiresAt time.Time, attemptID string) (string, error) {
	// An empty repository or tag would mean every one.
	if !registry.InProject(projectID, repository) || !registry.ValidTag(tag) || attemptID == "" || !expiresAt.After(time.Now()) {
		return "", fmt.Errorf("registry token of attempt %q: repository %q, tag %q, end %s", attemptID, repository, tag, expiresAt)
	}
	return h.newRegistryToken(ctx, &registryToken{ProjectID: projectID, Kind: registry.KindBuild, Name: attemptID, Push: true,
		Repository: repository, Tag: tag, RefID: attemptID, ExpiresAt: &expiresAt})
}

// RevokeRegistryTokens deletes the logins issued for a build attempt.
func (h *Handler) RevokeRegistryTokens(ctx context.Context, projectID, attemptID string) error {
	_, err := h.regTokens.DeleteMany(ctx, pgdoc.M{"projectId": projectID, "kind": registry.KindBuild, "refId": attemptID})
	return err
}

// ---- the project's routes ----------------------------------------------------------------------

func (h *Handler) registryTokenProject(w http.ResponseWriter, r *http.Request) (*Project, *user.User, bool) {
	if h.regTokens == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "registry tokens are not configured")
		return nil, nil, false
	}
	u, ok := h.principal(w, r)
	if !ok {
		return nil, nil, false
	}
	p, ok := h.project(w, r, u, rbac.ProjectCloudResourceAPIAcc)
	return p, u, ok
}

const registryDisabled = "the registry takes no images at the moment: it was disabled by the platform operator"

// registryTakesTokens is the container registry a new token of the project is for. It refuses one when the project is
// attached to none, or to a disabled one.
func (h *Handler) registryTakesTokens(ctx context.Context, p *Project) (*externalservice.ExternalService, error) {
	refusal := httpx.NotFound("This project has no container registry")
	for _, id := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, id)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if es.IsRegistry() {
			if !es.IsDisabled() {
				return es, nil
			}
			refusal = httpx.NewError(http.StatusConflict, http.StatusConflict, registryDisabled)
		}
	}
	return nil, refusal
}

// registryTokenAudit records who made or revoked a token (never the token itself).
func (h *Handler) registryTokenAudit(u *user.User, p *Project, action string, t *registryToken) {
	ev := audit.ClientUserEvent(u.Sub, u.FullName())
	ev.EventContext = audit.ContextProject
	ev.Action = action
	ev.ResourceType = audit.ResourceProject
	ev.ResourceID = p.ID
	ev.ResourceDisplayName = p.Name
	ev.OrganizationID = p.OrganizationID
	ev.ProjectID = p.ID
	ev.ResourceMetadata = map[string]any{"field": "registryToken", "tokenId": t.ID[:12], "name": t.Name, "push": t.Push}
	ev.Outcome = audit.OutcomeSuccess
	h.audit.LogAsync(ev)
}

// customerRegistryTokens leaves out the logins of builds, which are the platform's.
func customerRegistryTokens(projectID string) pgdoc.M {
	return pgdoc.M{"projectId": projectID, "kind": pgdoc.M{"$in": []string{registry.KindUser, registry.KindCluster}}}
}

func (h *Handler) registryTokenList(w http.ResponseWriter, r *http.Request) {
	p, _, ok := h.registryTokenProject(w, r)
	if !ok {
		return
	}
	tokens := []registryToken{}
	if err := h.regTokens.Find(r.Context(), customerRegistryTokens(p.ID), &tokens, pgdoc.Sort(pgdoc.DescK("createdAt", pgdoc.KTime))); err != nil {
		h.fail(w, err)
		return
	}
	httpx.OK(w, tokens)
}

func (h *Handler) registryTokenCreate(w http.ResponseWriter, r *http.Request) {
	p, u, ok := h.registryTokenProject(w, r)
	if !ok {
		return
	}
	var req struct {
		Name      string     `json:"name"`
		Push      bool       `json:"push"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // a misspelt expiresAt would make a token without an end
	if err := dec.Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("the body must be {name, push, expiresAt?}, with expiresAt as an RFC 3339 time"))
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > 100 {
		h.fail(w, httpx.BadRequest("name must be 1 to 100 characters"))
		return
	}
	t := &registryToken{ProjectID: p.ID, Kind: registry.KindUser, Name: req.Name, Push: req.Push, Sub: u.Sub, ExpiresAt: req.ExpiresAt}
	if t.expired(time.Now()) {
		h.fail(w, httpx.BadRequest("expiresAt must be in the future"))
		return
	}
	secret, err := h.newRegistryToken(r.Context(), t)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.registryTokenAudit(u, p, audit.ActionCreate, t)
	httpx.OK(w, struct {
		registryToken
		Token string `json:"token"`
	}{*t, secret})
}

func (h *Handler) registryTokenDelete(w http.ResponseWriter, r *http.Request) {
	p, u, ok := h.registryTokenProject(w, r)
	if !ok {
		return
	}
	filter := customerRegistryTokens(p.ID)
	filter["_id"] = chi.URLParam(r, "tokenId")
	var t registryToken
	found, err := h.regTokens.FindOne(r.Context(), filter, &t)
	if err == nil && found {
		found, err = h.regTokens.DeleteOne(r.Context(), filter)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if !found {
		httpx.Err(w, http.StatusNotFound, http.StatusNotFound, "registry token not found")
		return
	}
	h.registryTokenAudit(u, p, audit.ActionDelete, &t)
	httpx.OK(w, map[string]any{})
}

// ---- the token service -------------------------------------------------------------------------

// registryRefusal is an answer of the token service that docker prints: 401 asks for another login, 403 says why not.
type registryRefusal struct {
	status int
	msg    string
}

func (e registryRefusal) Error() string { return e.msg }

var errRegistryLogin = registryRefusal{http.StatusUnauthorized, "unknown, revoked or expired registry token"}

func registryDenied(msg string) error { return registryRefusal{http.StatusForbidden, msg} }

// registryPass: GET /internal/registry/token?service=<registry host>&scope=repository:<name>:pull,push (scope repeats,
// or holds several with a space between), the token authentication of the distribution project. pkg/auth lets the path
// through: the login in the Basic header is the only proof, whoever carries it. A client that asks with a POST first gets
// the router's 405 and falls back to GET.
func (h *Handler) registryPass(w http.ResponseWriter, r *http.Request) {
	var scopes []string
	for _, s := range r.URL.Query()["scope"] {
		scopes = append(scopes, strings.Fields(s)...)
	}
	pass, expires, err := h.registryPassFor(r, scopes)
	now := time.Now().UTC()
	left := int(expires.Sub(now).Seconds())
	if err == nil && left < 1 {
		err = errRegistryLogin // it ended while its project and member were read
	}
	if err != nil {
		var no registryRefusal
		if !errors.As(err, &no) {
			slog.Error("registry token service", "err", err)
			no = registryRefusal{http.StatusServiceUnavailable, "the registry's token service is not available, try again"}
		}
		code := map[int]string{http.StatusUnauthorized: "UNAUTHORIZED", http.StatusForbidden: "DENIED"}[no.status]
		if no.status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		}
		if code == "" {
			code = "UNKNOWN"
		}
		registryJSON(w, no.status, map[string]any{"errors": []any{map[string]any{"code": code, "message": no.msg}}})
		return
	}
	registryJSON(w, http.StatusOK, map[string]any{"token": pass, "access_token": pass, // the second name is OAuth's
		"expires_in": left, "issued_at": now.Format(time.RFC3339)})
}

func registryJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// registryPassFor proves the login and signs what it has of the scopes. A login of the wrong shape is refused before
// anything is read, a wrong one of the right shape after one read, so nobody needs to count attempts: the logins hold
// 160 bits or more, and a limit per address would lock out the neighbours behind it.
func (h *Handler) registryPassFor(r *http.Request, scopes []string) (string, time.Time, error) {
	ctx, none := r.Context(), time.Time{}
	// The pass counts from here: a login revoked right after it was read is out PassLifetime later, however long the rest takes.
	begun := time.Now()
	name, secret, _ := r.BasicAuth()
	fnID, isFn := strings.CutPrefix(name, registryFunctionUser)
	isFn = isFn && function.ValidID(fnID)
	host := r.URL.Query().Get("service")

	var tok registryToken
	switch {
	case registryTokenRe.MatchString(secret) && h.regTokens != nil:
		isFn = false // any user name goes with a token
		found, err := h.regTokens.Get(ctx, hashSandboxKey(secret), &tok)
		if err != nil {
			return "", none, err
		}
		if !found || tok.expired(time.Now()) {
			return "", none, errRegistryLogin
		}
	case isFn && len(secret) == len(sandboxproxy.RegistryPassword(nil, name)) && h.fns != nil:
	default:
		return "", none, errRegistryLogin
	}
	es, err := h.esSvc.RegistryByHost(ctx, host)
	if err != nil {
		return "", none, err
	}
	if es == nil {
		return "", none, registryRefusal{http.StatusBadRequest, "service names no registry of this platform"}
	}
	cfg, err := es.RegistryConfig()
	if err != nil {
		return "", none, fmt.Errorf("provider %s: %w", es.ID, err)
	}
	if isFn {
		if subtle.ConstantTimeCompare([]byte(secret), []byte(sandboxproxy.RegistryPassword(cfg.PullKey, name))) != 1 {
			return "", none, errRegistryLogin
		}
		// The password outlives the function; the record is what says that it is still there.
		var fn functionDoc
		found, err := h.fns.Get(ctx, fnID, &fn)
		if err != nil {
			return "", none, err
		}
		if !found {
			return "", none, errRegistryLogin
		}
		tok = registryToken{ProjectID: fn.ProjectID, Kind: registry.KindFunction}
	}

	proj, err := h.registryLoginProject(ctx, &tok)
	if err != nil {
		return "", none, err
	}
	if !proj.HasService(es.ID) {
		return "", none, registryDenied("this project has no container registry")
	}
	login := registry.Login{Project: proj.ID, Repository: tok.Repository}
	switch {
	case !tok.Push:
		login.NoPush = registry.RefusedPush
	case !proj.IsEnabled():
		login.NoPush = "this project is suspended or being deleted: images can be pulled, not pushed"
	case es.IsDisabled():
		login.NoPush = registryDisabled
	}
	access, refused := login.Grant(scopes)
	if refused != "" {
		return "", none, registryDenied(refused)
	}
	subject := name
	if !isFn {
		subject = tok.Kind + "." + tok.ID[:12]
	}
	pass, expires, err := registry.Sign(cfg.SigningKey, registry.Claims{Subject: subject, Audience: cfg.Host, Access: access,
		Portal: registry.PortalClaim{Project: proj.ID, Kind: tok.Kind, QuotaBytes: cfg.QuotaBytes, Tag: tok.Tag}}, begun, tok.ExpiresAt)
	if err == nil && !isFn {
		touchLastUsed(h.regTokens, tok.ID, tok.LastUsedAt)
	}
	return pass, expires, err
}

// registryLoginProject is the login's project. A member's token needs its member's right to API credentials there, the
// right it was made with; a cluster's, a build's and a function's login hang on no member. A cluster's token needs its
// cluster, however that went away. While the project waits for its deletion its images are still pulled, as the deletion
// can be cancelled; once that has begun they are not.
func (h *Handler) registryLoginProject(ctx context.Context, tok *registryToken) (*Project, error) {
	proj, err := h.svc.GetProjectByID(ctx, tok.ProjectID)
	var he *httpx.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		return nil, errRegistryLogin
	}
	if err != nil {
		return nil, err
	}
	if proj.Status == StatusDeleteInProgress || proj.Status == StatusDeleted {
		return nil, registryDenied("this project is being deleted")
	}
	if tok.Kind == registry.KindCluster {
		there, err := h.cloud.DB().C("cloudResource").Exists(ctx, registryTokenCluster(tok))
		if err == nil && !there {
			err = errRegistryLogin
		}
		if err != nil {
			return nil, err
		}
	}
	if tok.Kind != registry.KindUser {
		return proj, nil
	}
	if _, err := h.users.Require(ctx, tok.Sub); err != nil && !errors.As(err, &he) {
		return nil, err
	} else if err != nil || !h.svc.CanAccess(ctx, tok.Sub, proj) ||
		!h.policy.HasProjectPermission(ctx, tok.Sub, proj, rbac.ProjectCloudResourceAPIAcc) {
		return nil, registryDenied("the member who made this token may no longer use the project's registry: make a new token")
	}
	return proj, nil
}
