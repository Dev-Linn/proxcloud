//go:build integration

package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/config"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/scheduler"
)

// timerDB is a PostgreSQL of this test's own (the other databases of this package are opt-in and CI has none).
func timerDB(t *testing.T) *pgdoc.DB {
	t.Helper()
	c, err := tcpostgres.Run(t.Context(), "postgres:17-alpine", tcpostgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := c.ConnectionString(t.Context(), "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgdoc.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return db
}

// The maintenance jobs run on a site whose scheduler is off, and then no charge job starts with them. Their own switch
// stops them and leaves the scheduler alone.
func TestMaintenanceRunsWithBillingOff(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	l := lock.New(timerDB(t))
	for _, tc := range []struct {
		name                   string
		schedulerOn, off       bool
		wantCharge, wantUpkeep bool
	}{
		{"scheduler off, as installed", false, false, false, true},
		{"scheduler on", true, false, true, true},
		{"a restored database", false, true, false, false},
		{"maintenance off alone", true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var charges, upkeep atomic.Int32
			job := func(name string, n *atomic.Int32) scheduler.Job {
				return scheduler.Job{Name: t.Name() + name, Spec: "* * * * * *", AtMostFor: time.Minute, Fn: func(context.Context) { n.Add(1) }}
			}
			sched, maintenance := scheduler.New(l), scheduler.New(l)
			if err := sched.Register(job("charge", &charges)); err != nil {
				t.Fatal(err)
			}
			if err := maintenance.Register(job("upkeep", &upkeep)); err != nil {
				t.Fatal(err)
			}
			var cfg config.Config
			cfg.Jobs.SchedulerEnabled, cfg.Jobs.MaintenanceOff = tc.schedulerOn, tc.off
			startTimers(&cfg, sched, maintenance, log)
			time.Sleep(3500 * time.Millisecond)
			drainTimers(t.Context(), log, sched, maintenance)
			if (charges.Load() > 0) != tc.wantCharge || (upkeep.Load() > 0) != tc.wantUpkeep {
				t.Errorf("%d charge runs and %d maintenance runs", charges.Load(), upkeep.Load())
			}
		})
	}
}

// A stop waits for a maintenance job that runs, and starts none after it.
func TestStopDrainsMaintenance(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	l := lock.New(timerDB(t))
	started, finished := make(chan struct{}, 8), atomic.Int32{}
	maintenance := scheduler.New(l)
	if err := maintenance.Register(scheduler.Job{Name: "slow", Spec: "* * * * * *", AtMostFor: time.Minute, Fn: func(ctx context.Context) {
		started <- struct{}{}
		select {
		case <-time.After(2 * time.Second):
			finished.Add(1)
		case <-ctx.Done():
		}
	}}); err != nil {
		t.Fatal(err)
	}
	startTimers(&config.Config{}, scheduler.New(l), maintenance, log)
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	drainTimers(ctx, log, scheduler.New(l), maintenance)
	if finished.Load() != 1 {
		t.Fatalf("the stop did not wait for the job: %d finished", finished.Load())
	}
	time.Sleep(1500 * time.Millisecond)
	if n := len(started); n != 0 {
		t.Errorf("%d runs after the stop", n)
	}
}
