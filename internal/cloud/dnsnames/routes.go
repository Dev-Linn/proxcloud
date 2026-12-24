package dnsnames

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Access is what a caller was allowed: whose credentials, and as whom.
type Access struct {
	Credentials *Credentials
	Owner, Sub  string
	// Allowed asks again, in the transaction that stores a token, whether the caller may still do it.
	Allowed func(context.Context) error
	// Audit records a change (CREATE, UPDATE, DELETE) or a check (CHECK) with what is safe to keep. nil: the caller's
	// router does it.
	Audit func(action string, c *Credential, check *CheckResult)
}

// Gate decides about one request and answers a refusal itself. change: the request stores, uses or removes a token.
type Gate func(w http.ResponseWriter, r *http.Request, change bool) (*Access, bool)

// Routes registers the credential routes below prefix, the same for a project and for the site:
//
//	GET    {prefix}/certificate-options               the DNS providers, with the fields of their forms
//	GET    {prefix}/dns-credentials                   the tokens: name, domains, what was proved; never the token
//	POST   {prefix}/dns-credentials                   {name, provider, token}
//	PUT    {prefix}/dns-credentials/{credId}          {name?, token?}
//	DELETE {prefix}/dns-credentials/{credId}
//	POST   {prefix}/dns-credentials/{credId}/check    {name?}: prove that the token may write for name
func Routes(r chi.Router, prefix string, gate Gate) {
	handle := func(change bool, f func(a *Access, r *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			a, ok := gate(w, r, change)
			if !ok {
				return
			}
			if a.Credentials == nil {
				httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, noKeyMsg)
				return
			}
			out, err := f(a, r)
			if httpx.WriteError(w, err) {
				return
			}
			httpx.OK(w, out)
		}
	}
	r.Get(prefix+"/certificate-options", handle(false, func(*Access, *http.Request) (any, error) {
		return map[string]any{"providers": Providers}, nil
	}))
	r.Get(prefix+"/dns-credentials", handle(false, func(a *Access, r *http.Request) (any, error) {
		return a.Credentials.List(r.Context(), a.Owner)
	}))
	r.Post(prefix+"/dns-credentials", handle(true, func(a *Access, r *http.Request) (any, error) {
		var req struct{ Name, Provider, Token string }
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		c, err := a.Credentials.Create(r.Context(), a.Owner, a.Sub, strings.TrimSpace(req.Name), req.Provider, strings.TrimSpace(req.Token), a.Allowed)
		if err != nil {
			return nil, err
		}
		a.audit("CREATE", c, nil)
		return c.view(), nil
	}))
	r.Put(prefix+"/dns-credentials/{credId}", handle(true, func(a *Access, r *http.Request) (any, error) {
		var req struct{ Name, Token string }
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		c, err := a.Credentials.Update(r.Context(), a.Owner, chi.URLParam(r, "credId"), strings.TrimSpace(req.Name), strings.TrimSpace(req.Token), a.Allowed)
		if err != nil {
			return nil, err
		}
		a.audit("UPDATE", c, nil)
		return c.view(), nil
	}))
	r.Delete(prefix+"/dns-credentials/{credId}", handle(true, func(a *Access, r *http.Request) (any, error) {
		c, left, err := a.Credentials.Delete(r.Context(), a.Owner, chi.URLParam(r, "credId"))
		if err != nil {
			return nil, err
		}
		a.audit("DELETE", c, nil)
		return map[string]any{"id": c.ID, "leftover": left}, nil
	}))
	r.Post(prefix+"/dns-credentials/{credId}/check", handle(true, func(a *Access, r *http.Request) (any, error) {
		var req struct{ Name string }
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		c, res, err := a.Credentials.Check(r.Context(), a.Owner, chi.URLParam(r, "credId"), strings.TrimSpace(req.Name))
		if err != nil {
			return nil, err
		}
		a.audit("CHECK", c, res)
		return struct {
			View
			Check *CheckResult `json:"check"`
		}{c.view(), res}, nil
	}))
}

func (a *Access) audit(action string, c *Credential, check *CheckResult) {
	if a.Audit != nil {
		a.Audit(action, c, check)
	}
}

// decode reads a small JSON body; an empty one is an empty request. The body may hold a token: neither it nor the
// decoder's error, which can quote it, is passed on.
func decode(r *http.Request, into any) error {
	err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(into)
	if err != nil && !errors.Is(err, io.EOF) {
		return httpx.BadRequest("Send a JSON object with text fields")
	}
	return nil
}
