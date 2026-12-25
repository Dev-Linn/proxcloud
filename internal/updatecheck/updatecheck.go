// Package updatecheck asks once a day which ProxCloud version is the newest (docs/update-check.md). The request carries
// a random id of the installation, so that the project can count installations; it carries nothing about the site.
package updatecheck

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/mod/semver"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/scheduler"
	"github.com/mutex-solutions/proxcloud/internal/version"
)

// endpoint is compiled into every release.
const endpoint = "https://updates.mutex.solutions/v1/proxcloud/check"

// signingKey puts the key together that signs the request: HMAC-SHA256(the receiver's master key, the version), so each
// release has its own. The image build of a release sets it (deploy/Dockerfile, maskkey/), and docker.yml checks the
// built image. Nil: this build has no key and sends nothing.
var signingKey func() []byte

const (
	releaseURL = "https://github.com/mutex-solutions/proxcloud/releases/tag/v"
	maxAnswer  = 4096
	timeout    = 10 * time.Second
	poll       = 10 * time.Minute // how often a replica looks whether the daily request is due
)

// The states of Status. The first three are fixed by the deployment or the build, the console switches the others.
const (
	StateEnvOff = "env_off"
	StateLog    = "log"
	StateNoKey  = "no_key"
	StateOn     = "on"
	StateOff    = "off"
)

// ErrFixed: the console cannot switch the check in the states env_off, log and no_key.
var ErrFixed = errors.New("the update check is set by the deployment or the build")

var stable = regexp.MustCompile(`^(0|[1-9]\d{0,3})\.(0|[1-9]\d{0,3})\.(0|[1-9]\d{0,3})$`)

// Checker holds the check of one process. Mode is on, off or log, Method is compose, helm or unknown
// (config.UpdateCheck). Tests set Key, Version and Endpoint. Key is called for each signature, so the key is not kept.
type Checker struct {
	DB                              *pgdoc.DB
	Mode, Method, Version, Endpoint string
	Key                             func() []byte
	Log                             *slog.Logger
}

func New(db *pgdoc.DB, mode, method string, log *slog.Logger) *Checker {
	return &Checker{DB: db, Mode: mode, Method: method, Version: version.String(), Key: signingKey, Endpoint: endpoint, Log: log}
}

// fixed is the state the deployment or the build sets, "" when the stored switch decides.
func (c *Checker) fixed() string {
	switch {
	case c.Mode == "off":
		return StateEnvOff
	case c.Mode == "log":
		return StateLog
	case c.Key == nil:
		return StateNoKey
	}
	return ""
}

// Ensure creates the table and, in a process that may send or show a request, its one row. A new row is due at once; a
// row that is there keeps its hour. The table is the one v0.17 made, whose default of next_at is 24 hours later, and
// that release needs a default after a rollback: so every INSERT names next_at.
func (c *Checker) Ensure(ctx context.Context) error {
	return c.DB.WithTx(ctx, func(tc context.Context) error {
		if err := c.DB.LockXact(tc, "updatecheck-schema-v1"); err != nil {
			return err
		}
		tx, err := c.DB.Tx(tc)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(tc, `CREATE TABLE IF NOT EXISTS "updateCheck" (
		 one boolean PRIMARY KEY DEFAULT true CHECK (one),
		 install_id uuid NOT NULL DEFAULT gen_random_uuid(),
		 enabled boolean NOT NULL DEFAULT true,
		 notice_dismissed boolean NOT NULL DEFAULT false,
		 next_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '24 hours' + random() * interval '30 minutes',
		 last_at timestamptz,
		 last_result text NOT NULL DEFAULT '',
		 latest_version text NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if s := c.fixed(); s == StateEnvOff || s == StateNoKey {
			return nil
		}
		_, err = tx.Exec(tc, `INSERT INTO "updateCheck" (next_at) VALUES (clock_timestamp()) ON CONFLICT DO NOTHING`)
		return err
	})
}

// Run asks once a day per installation until ctx ends, the first time at the first start: every replica looks whether
// the request is due, the scheduler's lock and the claim in Check let one of them send it. It does not need the
// scheduler's cron, which is off by default.
func (c *Checker) Run(ctx context.Context, sched *scheduler.Scheduler, now func(context.Context) time.Time) {
	switch c.fixed() {
	case StateEnvOff, StateNoKey:
		return
	case StateLog:
		if st, err := c.Status(ctx); err == nil {
			c.Log.Info("update check in log mode: this is the request, it is not sent", "request", "GET "+st.Endpoint, "headers", st.Headers)
		}
		return
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		_, _ = sched.RunLocked(ctx, "updateCheck", time.Minute, 0, now(ctx), c.Check)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Check sends the request when it is due, at most once. The claim commits before the request leaves, so a crash, a failure
// or a site without internet access costs a day and never a retry.
func (c *Checker) Check(ctx context.Context) {
	if c.fixed() != "" {
		return
	}
	var id, before string
	err := c.DB.Pool.QueryRow(ctx, `UPDATE "updateCheck" u SET last_at = clock_timestamp(), last_result = '',
		 next_at = clock_timestamp() + interval '24 hours' + random() * interval '30 minutes'
		FROM (SELECT last_result FROM "updateCheck") was
		WHERE u.enabled AND u.next_at <= clock_timestamp() RETURNING u.install_id::text, was.last_result`).Scan(&id, &before)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			c.Log.Warn("update check: the database did not answer", "err", err)
		}
		return
	}
	result, err := c.send(ctx, id)
	if ctx.Err() != nil {
		return // the process is stopping
	}
	if err != nil {
		c.Log.Warn("update check: the result was not stored", "err", err)
	}
	if result != "" && result != "ok" && result != before {
		// The error text stays out: it can name the site's proxy.
		c.Log.Info("update check: no newest version, the next try is in a day", "result", result)
	}
}

// send asks while it holds the row, and stores the result. The switch writes the same row, in any replica: turned off
// after the claim means no request, and turning it off waits for a request that is on its way. So once the console says
// off, nothing leaves. The result is "" when no request left.
func (c *Checker) send(ctx context.Context, id string) (result string, err error) {
	err = c.DB.WithTx(ctx, func(tc context.Context) error {
		tx, err := c.DB.Tx(tc)
		if err != nil {
			return err
		}
		// This process sends within timeout of here or not at all. The database gives the row back later than that, also
		// when the host of this process is gone and its connection still looks open.
		actx, cancel := context.WithTimeout(tc, timeout)
		defer cancel()
		if _, err := tx.Exec(actx, `SET LOCAL idle_in_transaction_session_timeout = '12s'`); err != nil {
			return err
		}
		held, err := tx.Exec(actx, `SELECT FROM "updateCheck" WHERE enabled AND install_id = $1 FOR UPDATE`, id)
		if err != nil || held.RowsAffected() == 0 {
			return err
		}
		var latest string
		result, latest = c.ask(actx, id)
		_, err = tx.Exec(tc, `UPDATE "updateCheck" SET last_result = $1,
		 latest_version = CASE WHEN $2 = '' THEN latest_version ELSE $2 END`, result, latest)
		return err
	})
	return result, err
}

// client keeps the outbound proxy settings of the process (HTTPS_PROXY, NO_PROXY) and follows no redirect, which would
// take the id to another host.
var client = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression, t.DisableKeepAlives = true, true
	return &http.Client{Transport: t, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}()

// ask sends one request. The result is ok, unreachable, http_<status> or bad_answer; latest is "" when not known.
func (c *Checker) ask(ctx context.Context, id string) (result, latest string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(), nil)
	if err != nil {
		return "unreachable", ""
	}
	for k, v := range c.headers(id, time.Now(), nonce()) {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return "unreachable", ""
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent: // counted; the receiver does not know the newest version yet
		return "ok", ""
	case http.StatusOK:
	default:
		return "http_" + strconv.Itoa(res.StatusCode), ""
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return "unreachable", ""
	}
	if latest = parse(body); latest == "" {
		return "bad_answer", ""
	}
	return "ok", latest
}

// parse returns the version of an answer, "" for anything that is not a stable release of this project: the answer is
// text from outside, and the console makes a link of it.
func parse(body []byte) string {
	var a struct{ Version, URL string }
	if len(body) > maxAnswer || json.Unmarshal(body, &a) != nil || !stable.MatchString(a.Version) || a.URL != releaseURL+a.Version {
		return ""
	}
	return a.Version
}

func (c *Checker) url() string { return c.Endpoint + "?method=" + c.Method }

// headers is every header the request carries (net/http adds Host, and Connection: close on HTTP/1.1). The sender, log
// mode and the console share it, so what is shown is what is sent.
func (c *Checker) headers(id string, now time.Time, nonce string) map[string]string {
	at := strconv.FormatInt(now.Unix(), 10)
	token := "none: this build has no signing key and never sends the request"
	if c.Key != nil {
		m := hmac.New(sha256.New, c.Key())
		m.Write([]byte(id + ":" + at + ":" + nonce))
		token = hex.EncodeToString(m.Sum(nil))
	}
	return map[string]string{
		"X-Client-Session": id,
		"X-Client-Version": c.Version,
		"X-Request-Time":   at,
		"X-Request-Id":     nonce,
		"X-Request-Token":  token,
		"User-Agent":       "ProxCloud",
		"Accept":           "application/json",
	}
}

func nonce() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// newer is latest when it is above current, else "".
func newer(latest, current string) string {
	if latest != "" && semver.Compare("v"+latest, "v"+current) > 0 {
		return latest
	}
	return ""
}

// Status is what the admin console shows. Headers are those of a request sent now.
type Status struct {
	State           string            `json:"state"`
	Endpoint        string            `json:"endpoint"`
	Headers         map[string]string `json:"headers,omitempty"`
	NextAt          *time.Time        `json:"nextAt,omitempty"`
	LastAt          *time.Time        `json:"lastAt,omitempty"`
	LastResult      string            `json:"lastResult,omitempty"`
	NoticeDismissed bool              `json:"noticeDismissed"`
	NewerVersion    string            `json:"newerVersion,omitempty"`
	NewerURL        string            `json:"newerUrl,omitempty"`
}

func (c *Checker) Status(ctx context.Context) (Status, error) {
	st := Status{State: c.fixed(), Endpoint: c.url()}
	if st.State == StateEnvOff || st.State == StateNoKey {
		return st, nil
	}
	var id, latest string
	enabled := true
	err := c.DB.Pool.QueryRow(ctx, `SELECT install_id::text, enabled, notice_dismissed, next_at, last_at, last_result, latest_version
		FROM "updateCheck"`).Scan(&id, &enabled, &st.NoticeDismissed, &st.NextAt, &st.LastAt, &st.LastResult, &latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Status{}, err
	}
	if id != "" {
		st.Headers = c.headers(id, time.Now(), nonce())
	}
	switch {
	case st.State == StateLog:
	case !enabled:
		st.State = StateOff
	default:
		st.State = StateOn
		if st.NewerVersion = newer(latest, c.Version); st.NewerVersion != "" {
			st.NewerURL = releaseURL + st.NewerVersion
		}
	}
	return st, nil
}

// Update stores the switch and the dismissed notice; nil keeps a value. It waits for a request that is on its way (send).
// Off and on again keeps the installation's id: a new one would count the installation twice.
func (c *Checker) Update(ctx context.Context, enabled, noticeDismissed *bool) error {
	if c.fixed() != "" {
		return ErrFixed
	}
	_, err := c.DB.Pool.Exec(ctx, `INSERT INTO "updateCheck" AS u (next_at, enabled, notice_dismissed)
		VALUES (clock_timestamp(), coalesce($1, true), coalesce($2, false)) ON CONFLICT (one) DO UPDATE
		SET enabled = coalesce($1, u.enabled), notice_dismissed = coalesce($2, u.notice_dismissed)`, enabled, noticeDismissed)
	return err
}

// Describe is the output of `proxcloud-api update-check`: what this build would send, without a database or a network.
// It never prints the key. docker.yml checks the signature of the example, whose id the receiver refuses.
func Describe(w io.Writer) {
	c := New(nil, "on", "unknown", nil)
	key := "present"
	if c.Key == nil {
		key = "absent"
	}
	fmt.Fprintf(w, "version: %s\nsigning key: %s\nrequest: GET %s\n", c.Version, key, c.url())
	h := c.headers("00000000-0000-0000-0000-000000000000", time.Now(), nonce())
	for _, k := range slices.Sorted(maps.Keys(h)) {
		fmt.Fprintf(w, "%s: %s\n", k, h[k])
	}
}
