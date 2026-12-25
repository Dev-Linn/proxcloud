package durablejobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A build runs under its job's lease and stops before another process may take the job: when a renewal finds the lease
// lost, and two thirds of a lease after the last renewal that held, even while a renewal hangs. A shutdown stops it
// too, and the lease is still renewed while it undoes what it made.
func TestWithLease(t *testing.T) {
	const lease = time.Second
	// stops answers how long a build ran before it was stopped.
	stops := func(renew func(context.Context) error) (ran time.Duration) {
		t.Helper()
		began := time.Now()
		err := WithLease(context.Background(), lease, renew, func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				ran = time.Since(began)
				if !errors.Is(context.Cause(ctx), ErrLeaseLost) || !LeaseLost(ctx) {
					t.Errorf("the build was stopped with the cause %v, lost %v; want the lost lease", context.Cause(ctx), LeaseLost(ctx))
				}
				return ctx.Err()
			case <-time.After(10 * lease):
				return errors.New("the build outlived its lease")
			}
		})
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		return ran
	}
	if took := stops(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }); took >= lease {
		t.Fatalf("a hanging renewal let the build run %v, past its lease of %v", took, lease)
	}
	var lost atomic.Int32
	stops(func(context.Context) error { lost.Add(1); return ErrLeaseLost })
	if lost.Load() != 1 {
		t.Fatalf("%d renewals after the lease was lost", lost.Load())
	}

	var renewed atomic.Int32
	err := WithLease(context.Background(), lease, func(context.Context) error { renewed.Add(1); return nil }, func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return errors.New("the build was stopped while its lease held")
		case <-time.After(3 * lease):
			return nil
		}
	})
	if err != nil || renewed.Load() < 5 {
		t.Fatalf("%v, %d renewals", err, renewed.Load())
	}

	ctx, stop := context.WithCancel(context.Background())
	renewed.Store(0)
	err = WithLease(ctx, lease, func(context.Context) error { renewed.Add(1); return nil }, func(ctx context.Context) error {
		stop()
		<-ctx.Done()
		if LeaseLost(ctx) {
			t.Error("a process that stops still has its lease, and undoes its build")
		}
		time.Sleep(lease) // undoing the build
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || renewed.Load() == 0 {
		t.Fatalf("%v, %d renewals while the stopped build undid itself", err, renewed.Load())
	}

	// The lease that goes after the stop is still heard, by the build and by what it calls with a clock of its own.
	ctx, stop = context.WithCancel(context.Background())
	_ = WithLease(ctx, lease, func(context.Context) error { return ErrLeaseLost }, func(ctx context.Context) error {
		inner, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		stop()
		<-inner.Done()
		time.Sleep(lease) // undoing the build
		if !LeaseLost(inner) {
			t.Error("a stopped build does not hear that its lease is lost")
		}
		return nil
	})
}
