package main

import (
	"context"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

// The contract the wiring relies on (finding 1, the wiring side): Run hands
// its worker (a startup trusted-root refresh alone can take 90 s) its own
// goroutine and returns at once, so the API boots in follow or pinned mode.
// On a branch build both modes build a reader that fetches nothing (the
// placeholder floor polarizes it, see below), so the blocking path is proven
// with the real fetching types on a follow reader in
// internal/templateupdates (TestCatalogRunFollowModeReturnsAtOnce and
// TestNewCatalogReaderNowRunAndAlerts). Here the contract Run has without a
// reader ("off" builds none) is checked: no worker, and Done of a reader that
// never ran is already closed for a cancel-and-join shutdown.
func TestCatalogReaderRunReturnsAtOnce(t *testing.T) {
	reader, err := templateupdates.NewCatalogReader(templateupdates.CatalogConfig{Mode: "off"})
	if err != nil || reader != nil {
		t.Fatalf("off must build no reader: %v %v", reader, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		reader.Run(ctx) // a nil receiver returns at once
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run blocked: the catalog worker would keep the API from starting")
	}
	select {
	case <-reader.Done():
	default:
		t.Fatal("a reader that never ran has no worker to join, Done must be closed")
	}
}

// The blocking path the release lead found: every build of this branch
// carries the placeholder catalogSerialFloor, so the default configuration
// (mode follow, the config's zero value) must still start. The exported
// constructor is the exact call cmd/api/main.go makes; on this branch it
// returns a reader that fetches nothing instead of an error (the fetching
// behaviour itself is proven in
// internal/templateupdates.TestNewCatalogReaderPlaceholderFloorFetchesNothing).
func TestCatalogReaderDefaultConfigStartsWithPlaceholderFloor(t *testing.T) {
	reader, err := templateupdates.NewCatalogReader(templateupdates.CatalogConfig{Mode: ""})
	if err != nil {
		t.Fatalf("the placeholder floor must not fail the API on any build of the branch: %v", err)
	}
	if reader == nil {
		t.Fatal("the default mode on this branch must build a (fetches-nothing) reader, not none")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		reader.Run(ctx) // the polarized worker must not start; Run returns at once
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run blocked: the catalog worker would keep the API from starting")
	}
	st, err := reader.CatalogStatus(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != "follow" || st.Refusal != "catalog_floor_not_set" {
		t.Fatalf("%+v", st)
	}
}
