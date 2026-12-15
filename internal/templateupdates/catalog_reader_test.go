package templateupdates

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type catalogSourceFunc func(context.Context, string) (catalogBytes, error)

func (f catalogSourceFunc) fetch(ctx context.Context, ref string) (catalogBytes, error) {
	return f(ctx, ref)
}

func TestCatalogOffSkipsAllIO(t *testing.T) {
	unexpected := func() { t.Fatal("unexpected IO in off mode") }
	r := CatalogReader{store: catalogStore{policy: catalogPolicy{mode: catalogOff}}, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) { unexpected(); return catalogBytes{}, nil })}
	for _, force := range []bool{true, false} {
		got, err := r.read(t.Context(), force)
		if err != nil || got.source != "builtin" || got.document != nil || got.failure != nil {
			t.Fatal(got, err)
		}
	}
	r.run(t.Context(), func(context.Context) error { unexpected(); return nil }, func(error) { unexpected() })
}

// The wiring contract cmd/api relies on (its start test builds no fetching
// reader on a branch, the placeholder floor refusing it): a follow-mode
// reader with a fake registry and root refresh, Run returns at once even
// while the worker's startup trusted-root refresh hangs.
func TestCatalogRunFollowModeReturnsAtOnce(t *testing.T) {
	r := CatalogReader{store: catalogStore{policy: catalogPolicy{mode: catalogFollow, floor: "20261210000000"}},
		now: time.Now,
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			t.Error("the worker must not fetch before the startup root refresh returns")
			return catalogBytes{}, nil
		})}
	entered := make(chan struct{})
	r.refreshRoot = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run blocked: the catalog worker would keep the API from starting")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never reached the root refresh")
	}
	cancel() // join it: Done is closed when the worker returns
	select {
	case <-r.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done never closed after cancel")
	}
}

func TestPGCatalogReaderFallbackAndCache(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	const floor = "20261212090000"
	st := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: floor}, verifier: catalogTestVerifier{}}
	if err := st.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	clock, _ := catalogStamp(floor)
	first, _ := catalogExample(t, floor)
	second, _ := catalogExample(t, "20261212100000")
	var calls atomic.Int32
	unreachable := errors.New("catalog_unreachable")
	r := CatalogReader{store: st, now: func() time.Time { return clock }, registry: catalogSourceFunc(func(_ context.Context, ref string) (catalogBytes, error) {
		if ref != "v1" {
			return catalogBytes{}, errors.New("wrong reference")
		}
		switch calls.Add(1) {
		case 1:
			return catalogBytes{}, unreachable
		case 2:
			return first, nil
		case 3:
			return catalogBytes{}, unreachable
		case 4:
			bad := second
			bad.Bundle = []byte("invalid")
			return bad, nil
		default:
			return second, nil
		}
	})}
	check := func(force bool, wantSource, wantSerial, wantFailure string, wantCalls int32) catalogSelection {
		t.Helper()
		got, err := r.read(ctx, force)
		if err != nil {
			t.Fatal(err)
		}
		var serial, failure string
		if got.document != nil {
			serial = got.document.Serial
		}
		if got.failure != nil {
			failure = got.failure.Error()
		}
		if got.source != wantSource || serial != wantSerial || failure != wantFailure || calls.Load() != wantCalls {
			t.Fatalf("got %s %s %s calls=%d", got.source, serial, failure, calls.Load())
		}
		return got
	}
	check(false, "builtin", "", "catalog_unreachable", 1)
	check(false, "builtin", "", "catalog_unreachable", 1)
	fresh := check(true, "registry", floor, "", 2)
	clock = clock.Add(cacheTTL - time.Second)
	cached := check(false, "last_good", floor, "", 2)
	if !fresh.checkedAt.Equal(cached.checkedAt) {
		t.Fatal("cache changed the checked time")
	}
	clock = clock.Add(time.Second)
	check(false, "last_good", floor, "catalog_unreachable", 3)
	check(false, "last_good", floor, "catalog_unreachable", 3)
	check(true, "last_good", floor, "fixture verification failed", 4)
	check(true, "registry", "20261212100000", "", 5)
}

func TestPGCatalogReaderCoalescesRefresh(t *testing.T) {
	db, _ := pgFixture(t)
	const floor = "20261212090000"
	st := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: floor}, verifier: catalogTestVerifier{}}
	if err := st.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, _ := catalogExample(t, floor)
	started := make(chan struct{})
	finish := make(chan struct{})
	var calls atomic.Int32
	r := CatalogReader{store: st, now: time.Now, registry: catalogSourceFunc(func(ctx context.Context, _ string) (catalogBytes, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-finish:
			return first, nil
		case <-ctx.Done():
			return catalogBytes{}, ctx.Err()
		}
	})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := r.read(ctx, true); done <- err }()
	<-started
	cancel()
	if !errors.Is(<-done, context.Canceled) {
		t.Fatal("canceled waiter")
	}
	// The original refresh remains live. A second forced caller joins the
	// same flight before its own context is canceled.
	other, cancelOther := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelOther()
	if _, err := r.read(other, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second waiter: %v", err)
	}
	close(finish)
	select {
	case <-r.flight.DoChan("refresh", func() (any, error) { return nil, nil }):
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not finish")
	}
	got, err := r.read(t.Context(), false)
	if err != nil || got.document == nil || got.document.Serial != floor || calls.Load() != 1 {
		t.Fatalf("cached result %v err %v calls %d", got.source, err, calls.Load())
	}
}

func TestPGCatalogTimeoutFallback(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	const floor = "20261212090000"
	st := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: floor}, verifier: catalogTestVerifier{}}
	if err := st.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r := CatalogReader{store: st, now: time.Now, fetchTimeout: 10 * time.Millisecond, registry: catalogSourceFunc(func(ctx context.Context, _ string) (catalogBytes, error) {
		<-ctx.Done()
		return catalogBytes{}, ctx.Err()
	})}
	got, err := r.read(ctx, true)
	if err != nil || got.source != "builtin" || got.document != nil || !errors.Is(got.failure, context.DeadlineExceeded) {
		t.Fatalf("no cache: %+v %v", got, err)
	}
	raw, _ := catalogExample(t, floor)
	if _, err := st.accept(ctx, raw); err != nil {
		t.Fatal(err)
	}
	got, err = r.read(ctx, true)
	if err != nil || got.source != "last_good" || got.document == nil || got.document.Serial != floor || !errors.Is(got.failure, context.DeadlineExceeded) {
		t.Fatalf("saved catalog: %+v %v", got, err)
	}
}

type concurrentCatalogVerifier struct {
	catalogTestVerifier
	before func()
}

func (v *concurrentCatalogVerifier) verifyCatalog(ctx context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	if v.before != nil {
		f := v.before
		v.before = nil
		f()
	}
	return v.catalogTestVerifier.verifyCatalog(ctx, raw)
}

func TestPGCatalogConcurrentLastGood(t *testing.T) {
	db, _ := pgFixture(t)
	ctx := t.Context()
	const floor = "20261212090000"
	st := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: floor}, verifier: catalogTestVerifier{}}
	if err := st.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := catalogExample(t, floor)
	latest, mark := catalogExample(t, "20261212100000")
	if _, err := st.accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	reader := st
	reader.verifier = &concurrentCatalogVerifier{before: func() {
		if _, err := st.accept(ctx, latest); err != nil {
			t.Fatal(err)
		}
	}}
	got, _, err := reader.lastGood(ctx)
	if err != nil || got == nil || got.Serial != mark.Serial {
		t.Fatalf("stale cache after concurrent refresh: %+v %v", got, err)
	}
}
