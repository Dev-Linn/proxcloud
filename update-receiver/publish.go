package main

import (
	"context"
	"crypto"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	audience = "https://updates.mutex.solutions"
	issuer   = "https://token.actions.githubusercontent.com"
	keysFor  = 10 * time.Minute // GitHub's key list is kept
	keysWait = 5 * time.Second  // an answer of GitHub may take
	keysRest = 10 * time.Second // after a failed fetch
	maxBody  = 4096
)

// release takes a new version from the CI of the app.
func (s *service) release(w http.ResponseWriter, r *http.Request, a *app) int {
	if ok, err := s.trusted(r, a); err != nil {
		return s.failed(r, "release", err)
	} else if !ok {
		return http.StatusUnauthorized
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return http.StatusBadRequest
	}
	name, next, rollback, ok := parseRelease(body, a)
	if !ok {
		return http.StatusBadRequest
	}
	// One at a time: of two at once, the lower one cannot win.
	s.publishing.Lock()
	defer s.publishing.Unlock()
	if now, ok := s.current(a, name); ok && !rollback && below(next.version, now.version) {
		return http.StatusConflict
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbWait)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO published (app, channel, version, notes, set_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (app, channel) DO UPDATE SET version = excluded.version, notes = excluded.notes, set_at = excluded.set_at`,
		a.name, name, next.version, next.notes, s.now().Unix()); err != nil {
		return s.failed(r, "release", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published[channel{a.name, name}] = next
	return http.StatusNoContent
}

// parseRelease takes the four fields by their exact names, and nothing else.
func parseRelease(body []byte, a *app) (name string, r release, rollback, ok bool) {
	var fields map[string]any
	if !utf8.Valid(body) || json.Unmarshal(body, &fields) != nil {
		return
	}
	name = "stable"
	for field, value := range fields {
		text, isText := value.(string)
		switch field {
		case "version":
			r.version, ok = text, isText
		case "channel":
			name, ok = text, isText
		case "notes":
			r.notes, ok = text, isText
		case "rollback":
			rollback, ok = value.(bool)
		default:
			ok = false
		}
		if !ok {
			return
		}
	}
	ok = isVersion(r.version) && (name != "stable" || stable.MatchString(r.version)) &&
		slices.Contains(a.Channels, name) && len(a.answer(r)) <= maxAnswer
	return
}

// trusted: who may publish an app is one workflow file on one branch of one repository, proved by the token GitHub signs
// for a job. The claims are compared first, so that a stranger's token does not make the service ask GitHub.
func (s *service) trusted(r *http.Request, a *app) (bool, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		return false, nil
	}
	var head struct{ Alg, Kid string }
	var claims struct {
		Iss          string
		Aud          any // a list is refused
		Exp, Nbf     int64
		RepositoryID string `json:"repository_id"`
		WorkflowRef  string `json:"workflow_ref"`
	}
	now := s.now()
	if !decode(parts[0], &head) || !decode(parts[1], &claims) || head.Alg != oidc.RS256 ||
		claims.Iss != issuer || claims.Aud != audience || claims.Exp <= now.Unix() || claims.Nbf == 0 || claims.Nbf > now.Unix() ||
		claims.RepositoryID != a.Publish.RepositoryID || claims.WorkflowRef != a.Publish.WorkflowRef {
		return false, nil
	}
	key, err := s.keys.get(s, head.Kid)
	if err != nil || key == nil {
		return false, err
	}
	verifier := oidc.NewVerifier(issuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{key}},
		&oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{oidc.RS256}, Now: s.now})
	_, err = verifier.Verify(r.Context(), token)
	return err == nil, nil
}

func decode(part string, into any) bool {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	return err == nil && json.Unmarshal(raw, into) == nil
}

// githubKeys are the keys GitHub signs the tokens of its jobs with.
type githubKeys struct {
	mu         sync.Mutex
	at, failed time.Time
	known      map[string]*rsa.PublicKey
}

// get returns nil for a key GitHub does not have, and an error when there is no good list.
func (k *githubKeys) get(s *service, kid string) (*rsa.PublicKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if now := s.now(); now.Sub(k.at) >= keysFor {
		if now.Sub(k.failed) < keysRest {
			return nil, errors.New("GitHub's keys could not be read a moment ago")
		}
		known, err := s.fetchKeys()
		if err != nil {
			k.failed = now
			return nil, err
		}
		k.at, k.known = now, known
	}
	return k.known[kid], nil
}

// fetchKeys does not end with the request that asks: somebody who hangs up would make it fail for everybody.
func (s *service) fetchKeys() (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(context.Background(), keysWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.keysURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %d", res.StatusCode)
	}
	var list struct {
		Keys []struct{ Kid, Kty, N, E string }
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&list); err != nil {
		return nil, err
	}
	known := map[string]*rsa.PublicKey{}
	for _, k := range list.Keys {
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kid != "" && k.Kty == "RSA" && errN == nil && errE == nil && len(e) <= 4 {
			known[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		}
	}
	if len(known) == 0 {
		return nil, errors.New("GitHub sent no keys")
	}
	return known, nil
}
