package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// Capture v1, https://posthog.com/docs/api/capture-v1
	posthogURL = "https://us.i.posthog.com/i/v1/analytics/events"
	pageSize   = 500
	old        = 48 * hour // events this old go as a historical migration
	maxPause   = time.Hour
	millis     = "2006-01-02T15:04:05.000Z"
	// A run changes about this many events and not more, old and new ones apart. Each is another page of the file, which
	// stays on the disk until Litestream has copied it: without a pause the disk fills.
	perRun = 20 * pageSize
)

// backoff: after a failed run the next one waits longer each time.
type backoff struct {
	pause time.Duration
	until time.Time
}

// event is one row of events that waits.
type event struct {
	app, hash, props string
	at               int64
}

type answer struct {
	Results map[string]struct{ Result, Details string }
}

var notJudged = errors.New("yesterday is not counted yet")

// sendEvents is the task posthog.
func (s *service) sendEvents(ctx context.Context) {
	if s.now().Before(s.posthog.until) {
		return
	}
	asked, err := s.sendWaiting(ctx)
	if errors.Is(err, notJudged) {
		return // no success either: an outage goes on being one
	}
	if err == nil {
		s.posthog = backoff{}
	} else {
		s.posthog.pause = min(max(2*s.posthog.pause, 5*time.Minute), maxPause)
		s.posthog.until = s.now().Add(max(s.posthog.pause, min(asked, maxPause)))
	}
	s.finished(ctx, "posthog", err)
}

// sendWaiting sends what is counted and not sent. asked is how long PostHog wants to be left alone.
func (s *service) sendWaiting(ctx context.Context) (asked time.Duration, err error) {
	if err := s.sendAgain(ctx); err != nil {
		return 0, err
	}
	now := s.now().Unix()
	var apps []string
	early := false
	for _, a := range s.apps {
		if a.Count == nil || !a.Count.PostHog {
			continue
		}
		yes, err := judged(ctx, s.db, a.name, now)
		if err != nil {
			return 0, err
		}
		if yes {
			apps = append(apps, a.name)
		} else {
			early = true
		}
	}
	if len(apps) == 0 {
		if early {
			return 0, notJudged
		}
		return 0, nil
	}
	kept := 0
	for _, part := range []struct {
		historical bool
		from, to   int64
	}{{true, 0, now - old}, {false, now - old, now + day}} {
		last := event{at: part.from}
		// row: the events of the last pages of which PostHog took none, over quota for example.
		for row, done := 0, 0; row < pageSize && done < perRun; {
			var page []event
			var more bool
			if page, last, more, err = s.waiting(ctx, apps, last, part.to, now); err != nil {
				return 0, err
			}
			if !more {
				break
			}
			if len(page) == 0 {
				continue
			}
			got, wait, err := s.post(ctx, page, part.historical)
			if err != nil {
				return wait, err
			}
			left, err := s.mark(ctx, page, got)
			if err != nil {
				return 0, err
			}
			kept += left
			done += len(page) - left
			if row += left; left < len(page) {
				row = 0
			}
		}
	}
	if kept > 0 {
		return 0, fmt.Errorf("PostHog did not take %d events yet", kept)
	}
	return 0, nil
}

// sendAgain lets events that were sent wait again after a change of the key, the newest first, page by page like the
// sending. send_again in meta is how far it is: the events before that time are still to do.
func (s *service) sendAgain(ctx context.Context) error {
	for n, done := 0, false; n < perRun && !done; n += pageSize {
		if err := inTx(ctx, s.db, func(tx *sql.Tx) error {
			var to, from int64
			if err := tx.QueryRow("SELECT value FROM meta WHERE key = 'send_again'").Scan(&to); errors.Is(err, sql.ErrNoRows) {
				done = true
				return nil
			} else if err != nil {
				return err
			}
			// No row: this is the last page, and from stays 0.
			err := tx.QueryRow("SELECT at FROM events WHERE at < ? ORDER BY at DESC LIMIT 1 OFFSET ?", to, pageSize-1).Scan(&from)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if _, err := tx.Exec("UPDATE events SET sent = 0 WHERE sent = 1 AND at >= ? AND at < ?", from, to); err != nil {
				return err
			}
			if from == 0 {
				_, err = tx.Exec("DELETE FROM meta WHERE key = 'send_again'")
			} else {
				_, err = tx.Exec("UPDATE meta SET value = ? WHERE key = 'send_again'", from)
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// waitingPage reads pageSize events and not more, also when none of them may be sent: there is one connection, and the
// checks need it too. The app is compared outside of the page, or SQLite reads every event of the app. props is NULL for
// an event that may not be sent. Only installations that count, and whose first day is judged: a clock that is fast can
// give an installation its second day before that.
const waitingPage = `SELECT w.app, w.id_hash, w.at, (SELECT e.props FROM counted c JOIN events e ON e.app = c.app AND e.id_hash = c.id_hash AND e.at = w.at
	WHERE c.app = w.app AND c.id_hash = w.id_hash AND c.first_seen < ?1 AND c.app IN (SELECT value FROM json_each(?2)))
	FROM (SELECT app, id_hash, at FROM events WHERE sent = 0 AND (at, app, id_hash) > (?3, ?4, ?5) AND at < ?6
		ORDER BY at, app, id_hash LIMIT ?7) w ORDER BY w.at, w.app, w.id_hash`

// waiting is the page after last. more is false when nothing was left to read.
func (s *service) waiting(ctx context.Context, apps []string, last event, to, now int64) (page []event, end event, more bool, err error) {
	list, err := json.Marshal(apps)
	if err != nil {
		return nil, last, false, err
	}
	rows, err := s.db.QueryContext(ctx, waitingPage, now-now%day, string(list), last.at, last.app, last.hash, to, pageSize)
	if err != nil {
		return nil, last, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var props sql.NullString
		if err := rows.Scan(&last.app, &last.hash, &last.at, &props); err != nil {
			return nil, last, false, err
		}
		more = true
		if props.Valid {
			page = append(page, event{last.app, last.hash, props.String, last.at})
		}
	}
	return page, last, more, rows.Err()
}

// uuid has the form of version 7. It is the same each time, so PostHog removes an event that is sent again.
func (e event) uuid() string {
	b := sha256.Sum256([]byte(e.app + ":" + e.hash + ":" + strconv.FormatInt(e.at, 10)))
	ms := binary.BigEndian.AppendUint64(nil, uint64(e.at)*1000)
	copy(b[:6], ms[2:])
	return format(b[:16], 7)
}

func format(b []byte, version byte) string {
	b[6], b[8] = b[6]&0x0f|version<<4, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// post sends one page. An error means that every event of it is kept.
func (s *service) post(ctx context.Context, page []event, historical bool) (got answer, wait time.Duration, err error) {
	type item struct {
		Event      string          `json:"event"`
		UUID       string          `json:"uuid"`
		DistinctID string          `json:"distinct_id"`
		Timestamp  string          `json:"timestamp"`
		Options    map[string]bool `json:"options"`
		Properties json.RawMessage `json:"properties"`
	}
	now := s.now().UTC().Format(millis)
	body := struct {
		CreatedAt  string `json:"created_at"`
		Historical bool   `json:"historical_migration,omitempty"`
		Batch      []item `json:"batch"`
	}{CreatedAt: now, Historical: historical}
	for _, e := range page {
		body.Batch = append(body.Batch, item{"installation_checked", e.uuid(), e.hash, time.Unix(e.at, 0).UTC().Format(millis),
			map[string]bool{"process_person_profile": false, "disable_skew_correction": true}, json.RawMessage(e.props)})
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return got, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.posthogURL, bytes.NewReader(raw))
	if err != nil {
		return got, 0, err
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id) // never fails (crypto/rand)
	for name, value := range map[string]string{"Authorization": "Bearer " + s.posthogKey, "Content-Type": "application/json",
		"User-Agent": "app-updates/" + version, "PostHog-Sdk-Info": "app-updates/" + version, "PostHog-Request-Id": format(id, 4),
		"PostHog-Attempt": "1", "PostHog-Request-Timestamp": now} {
		req.Header.Set(name, value)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return got, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return got, time.Duration(min(max(seconds, 0), hour)) * time.Second, fmt.Errorf("PostHog answered %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&got); err != nil {
		return got, 0, errors.New("PostHog's answer could not be read")
	}
	return got, 0, nil
}

// mark stores what PostHog said of each event, and returns how many are kept.
func (s *service) mark(ctx context.Context, page []event, got answer) (kept int, err error) {
	return kept, inTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, e := range page {
			r, ok := got.Results[e.uuid()]
			sent := 1 // ok, warning, or a word this program does not know
			switch {
			case !ok || r.Result == "retry" || r.Result == "drop" && strings.Contains(r.Details, "_over_quota"):
				kept++
				continue
			case r.Result == "drop":
				sent = 2
			}
			if _, err := tx.Exec("UPDATE events SET sent = ? WHERE app = ? AND id_hash = ? AND at = ?", sent, e.app, e.hash, e.at); err != nil {
				return err
			}
		}
		return nil
	})
}
