package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
)

const (
	hour, day  = 3600, 86400
	window     = hour      // how far the clock of an installation may be off
	gap        = 20 * hour // an installation asks every 24 hours, and its clock may have moved by an hour or two
	newPerHour = 100       // new ids of one app, of everybody together
	dbWait     = 4 * time.Second
)

var (
	route  = regexp.MustCompile(`^/v1/([a-z][a-z0-9-]{1,31})/(check|latest|release)$`)
	uuid4  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	hex64  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	clock  = regexp.MustCompile(`^\d{10}$`)
	replay = errors.New("not later than the last request of this id")
)

// ServeHTTP answers port 8080. There is no http.ServeMux, because it redirects. The path is compared as it was sent.
func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, path := "none", "other"
	status, cache := http.StatusNotFound, "no-store"
	var body []byte
	defer func() {
		if p := recover(); p != nil {
			log.Printf("panic: %v", p)
			status, body = http.StatusServiceUnavailable, nil
		}
		w.Header().Set("Cache-Control", cache)
		if status == http.StatusOK && body != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
		s.metrics.add(requestKey{name, path, status})
	}()
	if r.URL.EscapedPath() == "/v1/healthz" {
		if path = "healthz"; r.Method == http.MethodGet {
			status = s.health(r.Context())
		}
		return
	}
	m := route.FindStringSubmatch(r.URL.EscapedPath())
	if m == nil {
		return
	}
	path = m[2]
	a := s.apps[m[1]]
	if a == nil {
		return
	}
	name = a.name
	switch {
	case path == "release" && r.Method == http.MethodPut:
		status = s.release(w, r, a)
	case path == "check" && r.Method == http.MethodGet && a.Count != nil:
		status, body = s.check(r, a)
	case path == "latest" && r.Method == http.MethodGet:
		if status, body = s.newest(a, r.URL.Query()); status == http.StatusOK {
			cache = "public, max-age=300"
		}
	}
}

// chosen is the channel a request asks for, "" for one the app does not have.
func (a *app) chosen(q url.Values) string {
	if !q.Has("channel") {
		return "stable"
	}
	if name := q.Get("channel"); slices.Contains(a.Channels, name) {
		return name
	}
	return ""
}

func (s *service) current(a *app, name string) (release, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.published[channel{a.name, name}]
	return r, ok
}

func (s *service) newest(a *app, q url.Values) (int, []byte) {
	name := a.chosen(q)
	if name == "" {
		return http.StatusBadRequest, nil
	}
	if r, ok := s.current(a, name); ok {
		return http.StatusOK, a.answer(r)
	}
	return http.StatusNoContent, nil
}

func sign(key []byte, message string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(message))
	return m.Sum(nil)
}

// request is one check that is signed correctly.
type request struct {
	hash, version, channel string
	at                     int64
	dimensions             map[string]string
}

func (s *service) check(r *http.Request, a *app) (int, []byte) {
	h, q := r.Header.Get, r.URL.Query()
	id, at, nonce, token := h("X-Client-Session"), h("X-Request-Time"), h("X-Request-Id"), h("X-Request-Token")
	in := request{version: h("X-Client-Version"), channel: a.chosen(q), dimensions: map[string]string{}}
	ok := uuid4.MatchString(id) && clock.MatchString(at) && hex64.MatchString(nonce) && hex64.MatchString(token) &&
		isVersion(in.version) && in.channel != ""
	for name, values := range a.Count.Dimensions {
		in.dimensions[name] = q.Get(name)
		ok = ok && slices.Contains(values, q.Get(name))
	}
	if !ok {
		return http.StatusBadRequest, nil
	}
	in.at, _ = strconv.ParseInt(at, 10, 64) // ten digits
	now := s.now().Unix()
	if max(now-in.at, in.at-now) > window {
		return http.StatusUnauthorized, nil
	}
	// Each release signs with a key of its own, which .github/scripts/update_check_key.py derives in the same way.
	mac, _ := hex.DecodeString(token)
	if !hmac.Equal(mac, sign(sign(a.master, in.version), id+":"+at+":"+nonce)) {
		return http.StatusUnauthorized, nil
	}
	// A request that is not counted still gets its answer: the newest version is public, and an installation whose
	// release is blocked is the one that has to hear of it.
	if slices.Contains(a.Count.BlockedVersions, in.version) {
		s.metrics.notCounted(a.name, "blocked_version")
	} else {
		in.hash = hex.EncodeToString(sign(s.idSecret, a.name+":"+id))
		ctx, cancel := context.WithTimeout(r.Context(), dbWait)
		defer cancel()
		if err := s.record(ctx, a, in, now); errors.Is(err, replay) {
			return http.StatusConflict, nil
		} else if err != nil {
			return s.failed(r, "check", err), nil
		}
	}
	return s.newest(a, q)
}

// failed logs why the answer is 503, at most one line a minute. SQLite's errors name columns and no values.
func (s *service) failed(r *http.Request, what string, err error) int {
	if r.Context().Err() == nil { // the client is still there
		s.complain.Do(func() { log.Printf("%s: %v", what, err) })
	}
	return http.StatusServiceUnavailable
}

// record writes the installation and its event, or nothing.
func (s *service) record(ctx context.Context, a *app, in request, now int64) error {
	reason := ""
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		var last int64
		var before string
		err := tx.QueryRow("SELECT last_seen, version FROM installs WHERE app = ? AND id_hash = ?", a.name, in.hash).Scan(&last, &before)
		first := errors.Is(err, sql.ErrNoRows)
		if err != nil && !first {
			return err
		}
		// last_seen is a signed time, so no nonce is kept. First of all: a replay costs one read and uses up no limit.
		if !first && in.at <= last {
			return replay
		}
		if !a.limiter.AllowN(s.now(), 1) {
			reason = "rate_limit"
			return nil
		}
		// Once a day at most. So a known id is seen "on another day" only when a day has passed, and cannot fill the
		// database.
		if !first && in.at < last+gap {
			return nil
		}
		if first {
			// One counter per app for the new ids of everybody, so that it needs no address. An installation it turns
			// away comes back tomorrow; one that is known never meets it.
			res, err := tx.Exec(`INSERT INTO arrivals (app, hour, ids) VALUES (?1, ?2, 1)
				ON CONFLICT (app, hour) DO UPDATE SET ids = ids + 1 WHERE ids < ?3`, a.name, now/hour, newPerHour)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				reason = "hour_limit"
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO installs (app, id_hash, first_seen, last_seen, first_version, version)
			VALUES (?1, ?2, ?3, ?3, ?4, ?4) ON CONFLICT (app, id_hash) DO UPDATE SET last_seen = excluded.last_seen,
			version = excluded.version`, a.name, in.hash, in.at, in.version); err != nil {
			return err
		}
		var sent any // NULL: never send
		if a.Count.PostHog {
			sent = 0
		}
		_, err = tx.Exec("INSERT INTO events (app, id_hash, at, props, sent) VALUES (?, ?, ?, ?, ?)",
			a.name, in.hash, in.at, s.properties(a, in, first, before), sent)
		return err
	})
	if err == nil && reason != "" {
		s.metrics.notCounted(a.name, reason)
	}
	return err
}

// properties are what PostHog gets with the event (README.md, "PostHog").
func (s *service) properties(a *app, in request, first bool, before string) string {
	p := map[string]any{"$geoip_disable": true, "app": a.name, "channel": in.channel, "version": in.version, "first": first}
	if !first && before != in.version {
		p["previous_version"] = before
	}
	if r, ok := s.current(a, in.channel); ok {
		p["up_to_date"] = !below(in.version, r.version)
	}
	for name, value := range in.dimensions {
		p[name] = value
	}
	out, _ := json.Marshal(p) // strings and booleans: it cannot fail
	return string(out)
}

func (s *service) ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, dbWait)
	defer cancel()
	_, err := userVersion(ctx, s.db)
	return err == nil
}

// health is for a watcher outside.
func (s *service) health(ctx context.Context) int {
	if !s.metrics.taskSince(s.now().Add(-2*time.Hour), "count", "delete") || !s.ready(ctx) {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}
