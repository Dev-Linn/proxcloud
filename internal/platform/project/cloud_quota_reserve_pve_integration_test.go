//go:build integration

package project

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// Fifty server creates sent together against a quota of three servers: each one's row exists only minutes later, so
// the rows alone let all fifty pass. With the reservation exactly three pass, whatever the order, and the three that
// are released make room again. Before all that, a first create that could not make the tables does not leave them
// missing for the creates after it.
func TestPVEQuotaReservationHoldsParallelCreates(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("q"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = testcontainers.TerminateContainer(pgc) }()
	dsn, _ := pgc.ConnectionString(ctx, "sslmode=disable")
	db, err := pgdoc.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)

	h := &Handler{cloud: cloud.NewRepo(db)}
	h.SetPVEReservations(NewPVEReservationRepo(db))
	proj := &Project{ID: "p1", Quota: map[string]any{"servers": 3, "vcpus": 6, "gpu": map[string]any{"nvidia-p40": 2}}}
	other := &Project{ID: "p2", Quota: map[string]any{"servers": 1}}
	es := &externalservice.ExternalService{ID: "svc1"}
	demand := pveQuotaDemand{VCPUs: 2, RAMMb: 1024, Servers: 1, DiskGb: 10}

	// The database is empty: the first create of a pod makes the tables, outside its transaction. One that could not
	// (here its context had already ended; a short database outage does the same) answers 503, and the next one, with
	// the database there, must make them and reserve: before, the first attempt was the only one.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, herr := h.reservePVEServer(gone, proj, es, demand, "", 0, ""); herr == nil || herr.Status != http.StatusServiceUnavailable {
		t.Fatalf("a create without a database answered %v, want 503", herr)
	}
	if _, release, herr := h.reservePVEServer(ctx, proj, es, demand, "", 0, ""); herr != nil {
		t.Fatalf("the create after a failed first one answered %d: %s", herr.Status, herr.Msg)
	} else {
		release()
	}
	// The same for the row a create writes once its server is built: the cache makes its tables before its first
	// write, and one that failed must not fail every later write of the process.
	row := &cloud.CloudResource{ServiceID: es.ID, ExternalID: "100", Type: cloud.TypeNetwork, ProjectID: "p0"}
	if _, err := h.cloud.Insert(gone, row); err == nil {
		t.Fatal("a row write without a database succeeded")
	}
	if _, err := h.cloud.Insert(ctx, row); err != nil {
		t.Fatalf("the row write after a failed first one: %v", err)
	}

	// What the platform builds by itself it tries again by itself: attempts whose process died before the release
	// hold one server between them, not one each (issue #1195). Another holder's, and a tenant's create, count.
	for range 5 {
		if _, _, herr := h.reservePVEServer(ctx, other, es, demand, "", 0, "lb1"); herr != nil {
			t.Fatalf("the next attempt was refused for the ones before: %s", herr.Msg)
		}
	}
	for _, holder := range []string{"lb2", ""} {
		if _, _, herr := h.reservePVEServer(ctx, other, es, demand, "", 0, holder); herr == nil {
			t.Fatalf("holder %q passed a quota of 1 server that another build holds", holder)
		}
	}
	if _, release, herr := h.reservePVEServer(ctx, other, es, demand, "", 0, "lb1"); herr != nil {
		t.Fatal(herr.Msg)
	} else {
		release()
	}

	run := func(n int) (passed int64, releases []func()) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, release, herr := h.reservePVEServer(ctx, proj, es, demand, "", 0, "")
				if herr != nil {
					if herr.Status != http.StatusConflict {
						t.Errorf("a refused create answered %d: %s", herr.Status, herr.Msg)
					}
					return
				}
				atomic.AddInt64(&passed, 1)
				mu.Lock()
				releases = append(releases, release)
				mu.Unlock()
			}()
		}
		wg.Wait()
		return passed, releases
	}
	passed, releases := run(50)
	if passed != 3 {
		t.Fatalf("%d of 50 parallel creates passed a quota of 3 servers", passed)
	}
	// Another project's quota is its own: the three reservations are not counted against it.
	if _, release, herr := h.reservePVEServer(ctx, other, es, demand, "", 0, ""); herr != nil {
		t.Fatalf("another project was refused: %s", herr.Msg)
	} else {
		release()
	}
	// Every other check of the project's quota sees the building servers too.
	if herr := h.enforcePVEQuota(ctx, proj, es, pveQuotaDemand{VCPUs: 1}); herr == nil {
		t.Fatal("a resize passed while three building servers hold all 6 vCPUs")
	}
	// A create that ended gives its hold back: one release, one more create.
	releases[0]()
	if passed, more := run(10); passed != 1 {
		t.Fatalf("%d creates passed after one release", passed)
	} else {
		releases = append(releases[1:], more...)
	}
	for _, release := range releases {
		release()
	}
	if passed, _ := run(3); passed != 3 {
		t.Fatalf("%d of 3 creates passed an empty project", passed)
	}

	// A reservation whose create died with its pod runs out by itself.
	col := db.C("pveQuotaReservation")
	if _, err := col.SetFields(ctx, pgdoc.M{"projectId": "p1"}, pgdoc.M{"expiresAt": time.Now().UTC().Add(-time.Minute)}, nil); err != nil {
		t.Fatal(err)
	}
	if passed, releases := run(50); passed != 3 {
		t.Fatalf("%d creates passed once the old reservations ran out", passed)
	} else {
		for _, release := range releases {
			release()
		}
	}

	// GPUs: the count is held with the rest, and two creates never pick the same device.
	var gpuPassed int64
	var wg sync.WaitGroup
	var mu sync.Mutex
	picked := map[string]int{}
	inv := &pve.GPUInventory{Alias: "nvidia-p40", Free: []pve.GPUSlot{{MappingID: "gpu-a", Node: "n1"}, {MappingID: "gpu-b", Node: "n1"}, {MappingID: "gpu-c", Node: "n1"}}}
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, _, herr := h.reservePVEServer(ctx, proj, es, pveQuotaDemand{}, "nvidia-p40", 1, "")
			if herr != nil {
				return
			}
			atomic.AddInt64(&gpuPassed, 1)
			slots, err := h.reservePVEGPUSlots(ctx, es, id, inv, "n1", 1)
			if err != nil {
				t.Errorf("pick: %v", err)
				return
			}
			mu.Lock()
			picked[slots[0]]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if gpuPassed != 2 {
		t.Fatalf("%d of 20 parallel GPU creates passed a quota of 2", gpuPassed)
	}
	if len(picked) != 2 {
		t.Fatalf("two creates share a device: %v", picked)
	}
}
