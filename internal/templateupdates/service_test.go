package templateupdates

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// Placement: per node only the ACTIVE storages with import / images content, the provider's configured
// import storage first, nodes sorted; a placement not in that list is refused (fail closed).
func TestPlacementOptionsAndAllowed(t *testing.T) {
	up := pve.StorageNodeState{Active: true}
	caps := map[string]pve.StorageCapability{
		"a-import":   {Content: []string{"import"}, Nodes: map[string]pve.StorageNodeState{"pve1": up}},
		"nas-import": {Content: []string{"import", "iso"}, Nodes: map[string]pve.StorageNodeState{"pve1": up, "pve2": up}},
		"local-zfs":  {Content: []string{"images", "rootdir"}, Nodes: map[string]pve.StorageNodeState{"pve2": up, "pve1": up, "pve3": {}}},
		"ceph":       {Content: []string{"images"}, Nodes: map[string]pve.StorageNodeState{"pve1": up}},
		"esx-1":      {Type: pve.TypeESXi, Content: []string{"import"}, Nodes: map[string]pve.StorageNodeState{"pve1": up, "pve4": up}}, // read-only
		"iso-only":   {Content: []string{"iso"}, Nodes: map[string]pve.StorageNodeState{"pve4": up}},
	}
	got := PlacementOptions(caps, "nas-import")
	want := []PlacementOption{
		{Node: "pve1", ImportStorages: []string{"nas-import", "a-import"}, DiskStorages: []string{"ceph", "local-zfs"}},
		{Node: "pve2", ImportStorages: []string{"nas-import"}, DiskStorages: []string{"local-zfs"}},
		{Node: "pve4", ImportStorages: []string{}, DiskStorages: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("options:\n got %+v\nwant %+v", got, want)
	}
	if out := PlacementOptions(nil, ""); out == nil || len(out) != 0 {
		t.Fatalf("no storage: %#v (must be an empty list, not null)", out)
	}
	for _, c := range []struct {
		node, imp, disk string
		ok              bool
	}{
		{"pve1", "nas-import", "local-zfs", true},
		{"pve1", "a-import", "ceph", true},
		{"pve2", "a-import", "local-zfs", false},   // import storage not on that node
		{"pve2", "nas-import", "ceph", false},      // disk storage not on that node
		{"pve3", "nas-import", "local-zfs", false}, // inactive there
		{"pve1", "local-zfs", "nas-import", false}, // contents swapped
		{"pve4", "", "", false},
		{"pve9", "nas-import", "local-zfs", false}, // unknown node
	} {
		if PlacementAllowed(got, c.node, c.imp, c.disk) != c.ok {
			t.Errorf("PlacementAllowed(%s, %s, %s) != %v", c.node, c.imp, c.disk, c.ok)
		}
	}
}

// A list served from the cache answers the time GitHub was asked, not the time of the read; Check now, other sandbox
// names and an expired cache ask GitHub again and answer the time of that call.
func TestDiscoverCachedListKeepsCheckedAt(t *testing.T) {
	asked := 0
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := t0
	s := &Service{Token: func(context.Context) (string, string, error) { return "fake-token", "int-1", nil },
		now: func() time.Time { return clock }}
	s.SetRegistryFactory(func(string) (Registry, error) { asked++; return &fakeRegistry{}, nil })
	ctx := context.Background()
	for _, c := range []struct {
		name      string
		at        time.Duration
		sandbox   string
		refresh   bool
		asked     int
		checkedAt time.Duration
	}{
		{"first read", 0, "ubuntu", false, 1, 0},
		{"cached read", time.Minute, "ubuntu", false, 1, 0},
		{"check now", 90 * time.Second, "ubuntu", true, 2, 90 * time.Second},
		{"other sandbox names", 100 * time.Second, "debian", false, 3, 100 * time.Second},
		{"cache about to expire", 100*time.Second + cacheTTL - time.Second, "debian", false, 3, 100 * time.Second},
		{"cache expired", 100*time.Second + cacheTTL, "debian", false, 4, 100*time.Second + cacheTTL},
	} {
		clock = t0.Add(c.at)
		d, err := s.Discover(ctx, nil, []string{c.sandbox}, c.refresh)
		if err != nil {
			t.Fatal(err)
		}
		if want := t0.Add(c.checkedAt); asked != c.asked || !d.CheckedAt.Equal(want) {
			t.Fatalf("%s: asked GitHub %d times, checkedAt %v, want %d and %v", c.name, asked, d.CheckedAt, c.asked, want)
		}
	}
}

// Use different published digests so a stale result cannot pass just by reporting a new check time.
func TestDiscoverUsesCurrentIntegration(t *testing.T) {
	ctx := t.Context()
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var reads, lookups int
	var configErr error
	value, id := "fixture-a", "integration-1"
	s := &Service{now: func() time.Time { return clock }, Token: func(context.Context) (string, string, error) {
		reads++
		return value, id, configErr
	}}
	raw, sums, disk := golden(t, "os")
	s.SetRegistryFactory(func(config string) (Registry, error) {
		lookups++
		var vmDigest, imageDigest string
		switch config {
		case "fixture-a":
			vmDigest, imageDigest = dg('1'), dg('a')
		case "fixture-b":
			vmDigest, imageDigest = dg('2'), dg('b')
		default:
			t.Fatal("unexpected registry configuration")
		}
		reg := &fakeRegistry{}
		reg.add("proxcloud-vm-debian-13", vmDigest, "2026-11-11T01:00:00Z", "debian-13-os-20261111000000-aaaaaaaaaaaa", artifactManifest(raw, sums, disk, false), raw, sums)
		img := &Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest, Config: &Descriptor{MediaType: "application/vnd.oci.image.config.v1+json"}, Layers: []Descriptor{{}}}
		reg.add("sandbox-base", imageDigest, "2026-11-11T01:00:00Z", "20261111-aaaaaaa", img)
		return reg, nil
	})
	check := func(wantVM, wantImage string, calls int, checkedAt time.Time, wantErr error) {
		t.Helper()
		before := reads
		d, err := s.Discover(ctx, nil, []string{"base"}, false)
		if !errors.Is(err, wantErr) || (wantErr != nil && d != nil) {
			t.Fatal("unexpected discovery result on configuration change", err)
		}
		if err == nil && (d == nil || len(d.VM) != 1 || d.VM[0].Latest == nil || d.VM[0].Latest.Digest != wantVM ||
			len(d.Sandbox) != 1 || d.Sandbox[0].Latest == nil || d.Sandbox[0].Latest.Digest != wantImage || !d.CheckedAt.Equal(checkedAt)) {
			t.Fatal("list or check time did not match the current integration")
		}
		if reads-before != 1 || lookups != calls {
			t.Fatalf("configuration reads %d, registry lookups %d; want 1 and %d", reads-before, lookups, calls)
		}
	}
	check(dg('1'), dg('a'), 1, clock, nil)
	clock = clock.Add(time.Second)
	value = "fixture-b" // same integration, replacement in place
	check(dg('2'), dg('b'), 2, clock, nil)
	last := clock
	clock = clock.Add(time.Second)
	check(dg('2'), dg('b'), 2, last, nil)
	id = "integration-2" // recreated with the same value
	check(dg('2'), dg('b'), 3, clock, nil)
	configErr = errors.New("configuration unavailable")
	check("", "", 3, time.Time{}, configErr)
	configErr = nil
	for _, empty := range []string{"", "  "} {
		value = empty
		check("", "", 3, time.Time{}, ErrNotConfigured)
	}
	value = "fixture-b"
	check(dg('2'), dg('b'), 4, clock, nil)
}

func TestDiscoverRefreshFailureDoesNotRestoreOldList(t *testing.T) {
	s := &Service{Token: func(context.Context) (string, string, error) { return "fixture", "one", nil }}
	var unavailable error
	lookups := 0
	s.SetRegistryFactory(func(string) (Registry, error) {
		lookups++
		return &fakeRegistry{listErr: unavailable}, nil
	})
	names := []string{"ubuntu", "base"}
	if _, err := s.Discover(t.Context(), nil, names, false); err != nil {
		t.Fatal(err)
	}
	if names[0] != "ubuntu" {
		t.Fatal("discovery reordered its caller's list")
	}
	unavailable = errors.New("registry unavailable")
	for _, refresh := range []bool{true, false} {
		if d, err := s.Discover(t.Context(), nil, names, refresh); d != nil || !errors.Is(err, unavailable) {
			t.Fatalf("refresh=%t: failed lookup hidden by the previous list: %v", refresh, err)
		}
	}
	unavailable = nil
	for _, query := range [][]string{names, {"base", "ubuntu"}} {
		if _, err := s.Discover(t.Context(), nil, query, false); err != nil {
			t.Fatal(err)
		}
	}
	if lookups != 4 {
		t.Fatalf("got %d registry calls, want four including recovery and a cache hit for reordered names", lookups)
	}
}

func TestDiscoverSlowLookupDoesNotDisplaceReplacement(t *testing.T) {
	ctx := t.Context()
	started, release := make(chan struct{}), make(chan struct{})
	var changed atomic.Bool
	var lookups atomic.Int32
	s := &Service{Token: func(context.Context) (string, string, error) {
		if changed.Load() {
			return "new-fixture", "same", nil
		}
		return "old-fixture", "same", nil
	}}
	s.SetRegistryFactory(func(value string) (Registry, error) {
		lookups.Add(1)
		if value == "old-fixture" {
			close(started)
			<-release
		}
		return &fakeRegistry{}, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := s.Discover(ctx, nil, nil, false)
		done <- err
	}()
	<-started
	changed.Store(true)
	_, err := s.Discover(ctx, nil, nil, false)
	close(release)
	if oldErr := <-done; oldErr != nil || err != nil {
		t.Fatal("concurrent discovery failed", oldErr, err)
	}
	if _, err := s.Discover(ctx, nil, nil, false); err != nil || lookups.Load() != 2 {
		t.Fatal("the earlier result displaced the replacement", err)
	}
}

// A slow first configuration read must not evict or overwrite a newer result.
func TestDiscoverDelayedConfiguration(t *testing.T) {
	for _, missing := range []bool{false, true} {
		ctx := t.Context()
		started, release := make(chan struct{}), make(chan struct{})
		var reads, calls atomic.Int32
		s := &Service{Token: func(context.Context) (string, string, error) {
			if reads.Add(1) == 1 {
				close(started)
				<-release
				if missing {
					return "", "", nil
				}
				return "older", "one", nil
			}
			return "newer", "one", nil
		}}
		s.SetRegistryFactory(func(string) (Registry, error) { calls.Add(1); return &fakeRegistry{}, nil })
		done := make(chan error, 1)
		go func() { _, err := s.Discover(ctx, nil, nil, false); done <- err }()
		<-started
		newer, err := s.Discover(ctx, nil, nil, false)
		close(release)
		oldErr := <-done
		if err != nil || (missing && !errors.Is(oldErr, ErrNotConfigured)) || (!missing && oldErr != nil) {
			t.Fatal("unexpected lookup result")
		}
		before := calls.Load()
		next, err := s.Discover(ctx, nil, nil, false)
		if err != nil || !next.CheckedAt.Equal(newer.CheckedAt) || calls.Load() != before {
			t.Errorf("delayed settings displaced the newer writer: missing=%v", missing)
		}
	}
}

// A read-only hit during Check now must not prevent the refresh from updating the cache.
func TestDiscoverRefreshOverlappingHit(t *testing.T) {
	ctx := t.Context()
	first := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	clock := first
	started, release := make(chan struct{}), make(chan struct{})
	var reads, calls atomic.Int32
	s := &Service{Token: func(context.Context) (string, string, error) {
		if reads.Add(1) == 2 {
			close(started)
			<-release
		}
		return "fixture", "test", nil
	}, now: func() time.Time { return clock }}
	s.SetRegistryFactory(func(string) (Registry, error) { calls.Add(1); return &fakeRegistry{}, nil })
	if _, err := s.Discover(ctx, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	clock = first.Add(time.Second)
	done := make(chan error, 1)
	go func() { _, err := s.Discover(ctx, nil, nil, true); done <- err }()
	<-started
	hit, err := s.Discover(ctx, nil, nil, false)
	close(release)
	if refreshErr := <-done; refreshErr != nil || err != nil || !hit.CheckedAt.Equal(first) || calls.Load() != 2 {
		t.Fatal("expected a cache hit while the refresh was reading settings")
	}
	refreshed := clock
	clock = clock.Add(time.Second)
	if next, err := s.Discover(ctx, nil, nil, false); err != nil || !next.CheckedAt.Equal(refreshed) || calls.Load() != 2 {
		t.Fatal("a cache hit superseded Check now")
	}
}

// What EnqueueVM refuses for the request itself is ErrRefused, so a caller that retries knows not to.
func TestEnqueueVMRefusalIsErrRefused(t *testing.T) {
	s := &Service{VMEnabled: true}
	if _, err := s.EnqueueVM(context.Background(), VMRequest{Digest: "pending", ConfirmDigest: "pending"}, "a"); !errors.Is(err, ErrRefused) ||
		err.Error() != "confirm the exact digest to import" {
		t.Fatalf("err %v", err)
	}
}
