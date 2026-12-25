package durablejobs

import (
	"context"
	"errors"
	"time"
)

// WithLease runs fn while its job's lease is held: renewed every third of lease, each renewal given that third at
// most, for as long as fn runs (its undo after a stop too). fn's context ends with ctx, when a renewal finds the lease
// lost, and two thirds of a lease after the start of the last renewal that held, whatever a renewal that hangs does:
// before another process may take the job, this one stops changing what the job owns. fn is told of a lost lease after
// its context ended for another reason too (LeaseLost): what it made is then the next run's.
func WithLease(ctx context.Context, lease time.Duration, renew func(context.Context) error, fn func(context.Context) error) error {
	work, lost, free := LeaseContext(ctx)
	defer free()
	expire := time.AfterFunc(lease*2/3, lost)
	defer expire.Stop()
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(lease / 3)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			began := time.Now()
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), lease/3)
			err := renew(rctx)
			rcancel()
			switch {
			case errors.Is(err, ErrLeaseLost):
				lost()
				return
			case err == nil:
				expire.Reset(lease*2/3 - time.Since(began))
			}
		}
	}()
	err := fn(work)
	close(done)
	<-stopped
	return err
}
