//go:build integration

package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/scheduler"
	"github.com/mutex-solutions/proxcloud/internal/updatecheck"
)

// The first request of a new installation leaves during the start of the API. A receiver that does not answer holds
// neither the start nor the stop, and a database that does not answer is no reason to stop.
func TestTheFirstUpdateCheckDoesNotHoldTheStart(t *testing.T) {
	db := timerDB(t)
	asked, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked <- struct{}{}
		<-release
	}))
	defer srv.Close()
	defer close(release)
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	uc := updatecheck.New(db, "on", "compose", log)
	uc.Key, uc.Endpoint = func() []byte { return []byte("key") }, srv.URL
	start := func() func() {
		t.Helper()
		var stop func()
		started := make(chan func(), 1)
		go func() {
			started <- startUpdateCheck(t.Context(), db, uc, scheduler.New(lock.New(db)), &admin.Handler{}, log)
		}()
		select {
		case stop = <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the start waits for the update check")
		}
		return func() {
			t.Helper()
			begin := time.Now()
			if stop(); time.Since(begin) > 5*time.Second {
				t.Errorf("the stop took %s", time.Since(begin))
			}
		}
	}

	// Another process holds the table's lock: the start goes on, and so does the stop.
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtext('updatecheck-schema-v1'))`); err != nil {
		t.Fatal(err)
	}
	start()()
	if logged.Len() != 0 {
		t.Errorf("a stop is no failure: %s", logged.String())
	}

	stop := start()
	select {
	case <-asked:
		t.Error("asked without its table")
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("no request at the first start")
	}
	stop()
	if !strings.Contains(logged.String(), "nextRequest=") {
		t.Errorf("the log says %q", logged.String())
	}

	_ = db.Close(t.Context())
	start()()
}
