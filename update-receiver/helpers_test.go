package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// The worked example of the contract: internal/updatecheck/updatecheck_test.go signs the same one, and
// .github/scripts/tests/test_update_check_key.py derives the same key.
const (
	master = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	theID  = "3f2b8c1e-9d47-4a6b-8e21-5c0d7f9a1b34"
	T      = int64(1798000000) // 2026-12-23 04:26:40, a Wednesday
	token  = "2a46ef64adefc1921f07ff010bb1f6b1d17176112a4b7b26b7fca5dbec7f4901"
	idHash = "27c6301214f9d25689b56e0b9d4b2dca64f98575416a1a11d9c55e6dcc03976a"

	otherMaster = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
)

var nonce = strings.Repeat("abcd1234", 8)

const twoApps = `apps:
  proxcloud:
    url: https://github.com/mutex-solutions/proxcloud/releases/tag/v{version}
    publish: {repository_id: "42", workflow_ref: ` + workflow + `}
    count:
      dimensions:
        method: [compose, helm, unknown]
      posthog: true
  other:
    url: https://dl.example.org/other/{version}
    channels: [stable, beta]
    publish: {repository_id: "43", workflow_ref: ` + workflow + `}
    count:
      dimensions:
        method: [helm]
        os: [linux, macos]
  pushed:
    url: https://dl.example.org/pushed/{version}
    channels: [stable, beta]
    publish: {repository_id: "42", workflow_ref: ` + workflow + `}
`

func env(name string) string {
	return map[string]string{"ID_SECRET": "test-id-secret", "MASTER_PROXCLOUD": master, "MASTER_OTHER": otherMaster, "POSTHOG_KEY": "phc_test"}[name]
}

// box is a service on a real file, with a clock the test sets.
type box struct {
	*service
	t    *testing.T
	path string
	mu   sync.Mutex
	at   int64
}

// setup has no limit per second, because the clock of a test stands still.
func setup(t *testing.T) *box { return setupWith(t, twoApps, filepath.Join(t.TempDir(), "test.db"), T) }

func setupWith(t *testing.T, config, path string, at int64) *box {
	t.Helper()
	set, err := load([]byte(config), env)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(path, time.Unix(at, 0).UTC().Format(time.DateOnly), time.Unix(at, 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b := &box{t: t, path: path, at: at}
	b.service = newService(set, db, func() time.Time {
		b.mu.Lock()
		defer b.mu.Unlock()
		return time.Unix(b.at, 0)
	})
	b.posthogURL, b.keysURL = "http://127.0.0.1:1/", "http://127.0.0.1:1/"
	for _, a := range b.apps {
		a.limiter.SetLimit(rate.Inf)
	}
	if err := b.prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *box) clock(at int64) *box {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.at = at
	return b
}

func (b *box) send(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	b.ServeHTTP(w, r)
	return w
}

func (b *box) get(path string) *httptest.ResponseRecorder {
	return b.send(httptest.NewRequest("GET", path, nil))
}

func mac(key []byte, text string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(text))
	return m.Sum(nil)
}

// ask is one signed request, with the parts a test may change.
type ask struct {
	id, version, query, app, master string
	at                              int64
}

func (a ask) request() *http.Request {
	set := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	set(&a.id, theID)
	set(&a.version, "0.17.0")
	set(&a.app, "proxcloud")
	set(&a.master, map[bool]string{true: otherMaster, false: master}[a.app == "other"])
	set(&a.query, map[bool]string{true: "?method=helm&os=linux", false: "?method=helm"}[a.app == "other"])
	if a.at == 0 {
		a.at = T
	}
	at := strconv.FormatInt(a.at, 10)
	r := httptest.NewRequest("GET", "/v1/"+a.app+"/check"+a.query, nil)
	for k, v := range map[string]string{"X-Client-Session": a.id, "X-Client-Version": a.version, "X-Request-Time": at, "X-Request-Id": nonce,
		"X-Request-Token": hex.EncodeToString(mac(mac([]byte(a.master), a.version), a.id+":"+at+":"+nonce))} {
		r.Header.Set(k, v)
	}
	return r
}

func with(r *http.Request, name, value string) *http.Request {
	r.Header.Set(name, value)
	return r
}

func install(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// daily sends the request of the installations from..to-1 at this time; the clock of the service moves there.
func (b *box) daily(from, to int, at int64, a ask) {
	b.t.Helper()
	b.clock(at)
	for n := from; n < to; n++ {
		a.id, a.at = install(n), at
		if got := b.send(a.request()).Code; got != 200 && got != 204 {
			b.t.Fatalf("installation %d: %d", n, got)
		}
	}
}

// hourlyAt runs the hourly tasks, which must succeed.
func (b *box) hourlyAt(at int64) {
	b.t.Helper()
	b.clock(at)
	b.metrics.tasks["count"], b.metrics.tasks["delete"] = time.Time{}, time.Time{}
	b.hourly(context.Background())
	if !b.metrics.taskSince(time.Unix(at, 0), "count", "delete") {
		b.t.Fatal("an hourly task failed")
	}
}

// rows is a query as text, one line per row.
func (b *box) rows(query string, args ...any) []string {
	b.t.Helper()
	rows, err := b.db.Query(query, args...)
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	columns, _ := rows.Columns()
	out := []string{}
	for rows.Next() {
		values, into := make([]sql.NullString, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			b.t.Fatal(err)
		}
		line := make([]string, len(columns))
		for i, v := range values {
			if line[i] = v.String; !v.Valid {
				line[i] = "NULL"
			}
		}
		out = append(out, strings.Join(line, " "))
	}
	return out
}

func (b *box) one(query string, args ...any) string {
	b.t.Helper()
	return strings.Join(b.rows(query, args...), "|")
}

func (b *box) exec(query string, args ...any) {
	b.t.Helper()
	if _, err := b.db.Exec(query, args...); err != nil {
		b.t.Fatal(err)
	}
}

const installs = "SELECT app, id_hash, first_seen, last_seen, first_version, version FROM installs ORDER BY app, id_hash"

// metric is the value of one line of /metrics, "" when it is not there.
func (b *box) metric(line string) string {
	b.t.Helper()
	w := httptest.NewRecorder()
	b.internal().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, l := range strings.Split(w.Body.String(), "\n") {
		if value, ok := strings.CutPrefix(l, "app_updates_"+line+" "); ok {
			return value
		}
	}
	return ""
}

func (b *box) active(app, window string) string {
	b.t.Helper()
	return b.metric(fmt.Sprintf(`active_installations{app="%s",window="%s"}`, app, window))
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s\n got: %v\nwant: %v", what, got, want)
	}
}

// logged collects what the program logs until the test ends.
func logged(t *testing.T) *syncBuffer {
	b := &syncBuffer{}
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return b
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func sorted(list []string) []string { return slices.Sorted(slices.Values(list)) }
