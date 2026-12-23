package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	_ "modernc.org/sqlite" // pure Go
)

const schemaVersion = 1

//go:embed schema.sql
var schema string

// One connection, so transactions run one after the other. Litestream reads the same file and makes the checkpoints,
// so SQLite makes none; without Litestream the -wal file grows until the program stops. secure_delete overwrites what is
// deleted.
const pragmas = "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)" +
	"&_pragma=wal_autocheckpoint(0)&_pragma=secure_delete(ON)&_pragma=temp_store(MEMORY)"

// openStore opens the database. It makes a new one only when firstStart is today's date (UTC): an empty database where
// there was a full one means that the restore went wrong, and going on would replace the backup by it.
func openStore(path, firstStart string, now time.Time) (*sql.DB, error) {
	first := firstStart == now.UTC().Format(time.DateOnly)
	refused := errors.New("there is no database, and FIRST_START is not today's date (UTC): " +
		"restore the backup, or set FIRST_START if there never was a database")
	if info, err := os.Stat(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else if (err != nil || info.Size() == 0) && !first {
		return nil, refused // before SQLite makes the file, which Litestream would copy
	}
	db, err := sql.Open("sqlite", "file:"+path+pragmas)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	err = func() error {
		version, err := userVersion(context.Background(), db)
		switch {
		case err != nil:
			return err
		case version > schemaVersion:
			return fmt.Errorf("the database has schema %d, this program knows %d", version, schemaVersion)
		case version == schemaVersion:
			return nil
		case !first:
			return refused
		}
		return inTx(context.Background(), db, func(tx *sql.Tx) error {
			_, err := tx.Exec(schema + fmt.Sprintf("PRAGMA user_version = %d;", schemaVersion))
			return err
		})
	}()
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// userVersion reads the file, so it also says whether the database answers.
func userVersion(ctx context.Context, db *sql.DB) (n int, err error) {
	return n, db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&n)
}

func inTx(ctx context.Context, db *sql.DB, do func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // after a commit it does nothing
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// prepare writes the decisions of the configuration, and reads what was published into memory.
func (s *service) prepare(ctx context.Context) error {
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, a := range s.apps {
			if a.Count == nil {
				continue
			}
			for _, j := range a.Count.Jumps {
				if _, err := tx.Exec(`INSERT INTO jumps (app, day, version, ids, accepted) VALUES (?, ?, ?, 0, ?)
					ON CONFLICT (app, day, version) DO UPDATE SET accepted = excluded.accepted`, a.name, j.Day, j.Version, *j.Count); err != nil {
					return err
				}
			}
		}
		if s.posthogKey == "" {
			return nil
		}
		// Another key is another project, which has nothing yet: it gets what is still here (sendAgain).
		sum := sha256.Sum256([]byte(s.posthogKey))
		key, last := hex.EncodeToString(sum[:8]), ""
		if err := tx.QueryRow("SELECT value FROM meta WHERE key = 'posthog_key'").Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if last == key {
			return nil
		}
		if last != "" {
			if _, err := tx.Exec("INSERT OR REPLACE INTO meta VALUES ('send_again', ?)", int64(math.MaxInt64)); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT OR REPLACE INTO meta VALUES ('posthog_key', ?)", key)
		return err
	})
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT app, channel, version, notes FROM published")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k channel
		var r release
		if err := rows.Scan(&k.app, &k.name, &r.version, &r.notes); err != nil {
			return err
		}
		s.published[k] = r
	}
	return rows.Err()
}
