package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
)

const (
	jump, times = 50, 3 // new ids of one version on one day: more than both is a jump, see count
	keep        = 90 * day
	judgeAfter  = hour + 5*60 // of the day: no request can carry a time of yesterday any more
)

// An installation asks every 24 hours and up to 40 minutes, and its clock may be an hour late: 26 hours are "a day".
func since(now int64) (h24, d7, d30 int64) { return now - 26*hour, now - 7*day, now - 30*day }

// hourly counts and deletes. One app or task that fails holds back no other.
func (s *service) hourly(ctx context.Context) {
	now := s.now().Unix()
	var errs []error
	for _, a := range s.apps {
		if a.Count != nil {
			if err := s.count(ctx, a.name, now); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", a.name, err))
			}
		}
	}
	s.finished(ctx, "count", errors.Join(errs...))
	s.finished(ctx, "delete", s.sweep(ctx, now))
}

func (s *service) finished(ctx context.Context, task string, err error) {
	if err == nil {
		s.metrics.taskDone(task, s.now())
	} else if ctx.Err() == nil { // the program is not stopping
		log.Printf("task %s: %v", task, err)
	}
}

// judged: count has run for yesterday, so the jumps up to then are known.
func judged(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, app string, now int64) (yes bool, err error) {
	return yes, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM daily WHERE app = ? AND day = date(?, 'unixepoch') AND active_24h IS NOT NULL)`,
		app, now-day).Scan(&yes)
}

// count runs once per UTC day. Every statement gives the same result when it runs twice.
func (s *service) count(ctx context.Context, app string, now int64) error {
	if now%day < judgeAfter {
		return nil
	}
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		if done, err := judged(ctx, tx, app, now); err != nil || done {
			return err
		}
		today := now - now%day
		// No row younger than keep was ever deleted, so the days of the last 89 are judged and counted again in full: a
		// missed run repairs itself, and an installation is added to its first day when it is seen on a second one.
		from := today - keep + day
		// A jump: more new ids of one version on one day than jump and than times the usual day, all versions together, of
		// the four weeks before.
		if _, err := tx.Exec(`INSERT INTO jumps (app, day, version, ids) SELECT app, date(first_seen, 'unixepoch') AS d, first_version, count(*) AS n
			FROM installs WHERE app = ?5 AND first_seen >= ?1 AND first_seen < ?2 GROUP BY d, first_version HAVING n > ?3 AND n * 28 > ?4 * (
				SELECT coalesce(sum(new), 0) FROM daily WHERE app = ?5 AND day >= date(d, '-28 days') AND day < d)
			ON CONFLICT (app, day, version) DO UPDATE SET ids = excluded.ids`, from, today, jump, times, app); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE daily SET new = 0 WHERE app = ?3 AND day >= date(?1, 'unixepoch') AND day < date(?2, 'unixepoch')`, from, today, app); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO daily (app, day, new) SELECT app, date(first_seen, 'unixepoch') AS d, count(*) FROM counted
			WHERE app = ?3 AND first_seen >= ?1 AND first_seen < ?2 GROUP BY d ON CONFLICT (app, day) DO UPDATE SET new = excluded.new`, from, today, app); err != nil {
			return err
		}
		h24, d7, d30 := since(now)
		_, err := tx.Exec(`INSERT INTO daily (app, day, active_24h, active_7d, active_30d) SELECT ?5, date(?1, 'unixepoch'), coalesce(sum(last_seen >= ?2), 0),
			coalesce(sum(last_seen >= ?3), 0), coalesce(sum(last_seen >= ?4), 0) FROM counted WHERE app = ?5 ON CONFLICT (app, day) DO UPDATE
			SET active_24h = excluded.active_24h, active_7d = excluded.active_7d, active_30d = excluded.active_30d`, today-day, h24, d7, d30, app)
		return err
	})
}

// sweep deletes, also for an app that is not counted any more or left the configuration. It writes a row each time, so
// that a database that takes no write is seen within the hour, and not when there is something to delete.
func (s *service) sweep(ctx context.Context, now int64) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, old := range []struct {
			from  string
			limit int64
		}{{"installs WHERE last_seen", now - keep}, {"events WHERE at", now - keep}, {"arrivals WHERE hour", now/hour - 24}} {
			if _, err := tx.Exec("DELETE FROM "+old.from+" < ?", old.limit); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT INTO meta VALUES ('swept', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", now)
		return err
	})
}
