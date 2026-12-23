package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type requestKey struct {
	app, path string
	status    int
}

// metrics are the numbers that are kept in memory. The others are read from the database when they are asked for.
type metrics struct {
	mu       *sync.Mutex
	requests map[requestKey]int
	skipped  map[[2]string]int
	tasks    map[string]time.Time
	backup   time.Time
}

// newMetrics: the tasks and the backup count as done at the start, so that an alert waits for a real delay.
func newMetrics(now time.Time) metrics {
	return metrics{mu: new(sync.Mutex), requests: map[requestKey]int{}, skipped: map[[2]string]int{}, backup: now,
		tasks: map[string]time.Time{"count": now, "delete": now, "posthog": now}}
}

func (m *metrics) add(k requestKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[k]++
}

func (m *metrics) notCounted(app, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skipped[[2]string{app, reason}]++
}

func (m *metrics) taskDone(task string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks[task] = now
}

func (m *metrics) taskSince(limit time.Time, tasks ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !slices.ContainsFunc(tasks, func(task string) bool { return m.tasks[task].Before(limit) })
}

// internal answers port 9090, which only the cluster reaches.
func (s *service) internal() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if !s.ready(r.Context()) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /backup", func(w http.ResponseWriter, _ *http.Request) {
		s.metrics.mu.Lock()
		defer s.metrics.mu.Unlock()
		s.metrics.backup = s.now()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.writeMetrics(r.Context(), w)
	})
	return mux
}

// series is one metric: its lines are `{labels} value`.
type series struct {
	name, kind, help string
	lines            []string
}

func (m *series) add(value any, labels ...string) {
	var pairs []string
	for i := 0; i < len(labels); i += 2 {
		pairs = append(pairs, fmt.Sprintf("%s=%q", labels[i], labels[i+1])) // names, versions and days: nothing to escape
	}
	set := ""
	if len(pairs) > 0 {
		set = "{" + strings.Join(pairs, ",") + "}"
	}
	m.lines = append(m.lines, fmt.Sprintf("%s%s %v", m.name, set, value))
}

func (m *series) write(w io.Writer) {
	if len(m.lines) > 0 {
		slices.Sort(m.lines)
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s\n", m.name, m.help, m.name, m.kind, strings.Join(m.lines, "\n"))
	}
}

func (s *service) writeMetrics(ctx context.Context, w io.Writer) {
	requests := series{name: "app_updates_requests_total", kind: "counter", help: "Requests on the public port."}
	skipped := series{name: "app_updates_not_counted_total", kind: "counter", help: "Checks that were answered and not counted."}
	tasks := series{name: "app_updates_task_last_success_timestamp_seconds", kind: "gauge", help: "Last success of a task, or the start of the program."}
	backup := series{name: "app_updates_backup_last_success_timestamp_seconds", kind: "gauge", help: "Last call of /backup, or the start of the program."}
	published := series{name: "app_updates_published_info", kind: "gauge", help: "The published version of a channel. Always 1."}
	func() {
		s.metrics.mu.Lock()
		defer s.metrics.mu.Unlock()
		for k, n := range s.metrics.requests {
			requests.add(n, "app", k.app, "path", k.path, "status", fmt.Sprint(k.status))
		}
		for k, n := range s.metrics.skipped {
			skipped.add(n, "app", k[0], "reason", k[1])
		}
		for task, at := range s.metrics.tasks {
			tasks.add(at.Unix(), "task", task)
		}
		backup.add(s.metrics.backup.Unix())
	}()
	for _, a := range s.apps {
		for _, name := range a.Channels {
			if r, ok := s.current(a, name); ok {
				published.add(1, "app", a.name, "channel", name, "version", r.version)
			}
		}
	}
	for _, m := range []*series{&requests, &skipped, &tasks, &backup, &published} {
		m.write(w)
	}
	// Without the database the lines above still tell the ages. One query after the other: there is one connection.
	ctx, cancel := context.WithTimeout(ctx, dbWait)
	defer cancel()
	if numbers, err := s.numbers(ctx); err == nil {
		for _, m := range numbers {
			m.write(w)
		}
	}
}

func (s *service) numbers(ctx context.Context) ([]*series, error) {
	active := series{name: "app_updates_active_installations", kind: "gauge", help: "Counted installations. 24h looks back 26 hours."}
	last := series{name: "app_updates_last_check_timestamp_seconds", kind: "gauge", help: "The newest check in the database."}
	jumps := series{name: "app_updates_jump_installations", kind: "gauge", help: "New ids of a jump that waits for a decision."}
	refused := series{name: "app_updates_posthog_refused", kind: "gauge", help: "Events PostHog refused for good."}
	now := s.now().Unix()
	h24, d7, d30 := since(now)
	counted := maps.Clone(s.apps)
	maps.DeleteFunc(counted, func(_ string, a *app) bool { return a.Count == nil })
	for name := range counted {
		var a, b, c, newest, bad int64
		if err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(last_seen >= ?2), 0), coalesce(sum(last_seen >= ?3), 0), coalesce(sum(last_seen >= ?4), 0),
			(SELECT coalesce(max(last_seen), 0) FROM installs WHERE app = ?1), (SELECT count(*) FROM events WHERE app = ?1 AND sent = 2)
			FROM counted WHERE app = ?1`, name, h24, d7, d30).Scan(&a, &b, &c, &newest, &bad); err != nil {
			return nil, err
		}
		active.add(a, "app", name, "window", "24h")
		active.add(b, "app", name, "window", "7d")
		active.add(c, "app", name, "window", "30d")
		refused.add(bad, "app", name)
		if newest > 0 {
			last.add(newest, "app", name)
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT j.app, j.day, j.version, coalesce(sum(i.last_seen / 86400 = i.first_seen / 86400), 0),
		coalesce(sum(i.last_seen / 86400 > i.first_seen / 86400), 0) FROM jumps j LEFT JOIN installs i
		ON i.app = j.app AND i.first_version = j.version AND date(i.first_seen, 'unixepoch') = j.day
		WHERE j.accepted IS NULL AND j.day >= date(?, 'unixepoch') GROUP BY j.app, j.day, j.version`, now-keep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, on, version string
		var once, again int
		if err := rows.Scan(&name, &on, &version, &once, &again); err != nil {
			return nil, err
		}
		if counted[name] != nil {
			jumps.add(once, "app", name, "day", on, "version", version, "seen", "once")
			jumps.add(again, "app", name, "day", on, "version", version, "seen", "again")
		}
	}
	return []*series{&active, &last, &jumps, &refused}, rows.Err()
}
