package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// The row a server create answers with takes nothing until its server exists: not the quota (the reservation holds
// it), not a GPU, and no write but the delete of a create that failed.
func TestPendingServerRow(t *testing.T) {
	req := pve.CreateServerReq{Name: "web-1", ImageSlug: "debian", Spec: pve.ServerSpec{Slug: "g1", VCPUs: 8, RAMMb: 8192, GPUModel: "nvidia-p40", GPUCount: 1}}
	building := cloud.CloudResource{ServiceID: "svc", Type: cloud.TypeServer, ExternalID: pve.NewBuildName(), Data: pendingServerData(req, "BUILD", "")}
	failed := cloud.CloudResource{ServiceID: "svc", Type: cloud.TypeServer, ExternalID: pve.NewBuildName(), Data: pendingServerData(req, "ERROR", "No capacity")}
	server := cloud.CloudResource{ServiceID: "svc", Type: cloud.TypeServer, ExternalID: "101",
		Data: map[string]any{"server": map[string]any{"flavor": map[string]any{"vcpus": 2, "ram": 2048, "extra_specs": map[string]any{}}}}}
	if !building.PendingCreate() || !failed.PendingCreate() || server.PendingCreate() {
		t.Fatal("PendingCreate")
	}
	if u := pveUsageOf([]cloud.CloudResource{building, failed, server}, "svc"); u.Servers != 1 || u.VCPUs != 2 || u.RAMMb != 2048 {
		t.Fatalf("usage %+v: want the server alone", u)
	}
	if usage, ok := cloud.GPUUsageFromResources([]cloud.CloudResource{building, failed}); !ok || len(usage) != 0 {
		t.Fatalf("GPU usage %v, %v: want none, and known", usage, ok)
	}
	if herr := pendingServerErr(&building, true); herr == nil || herr.Status != http.StatusConflict {
		t.Fatal("a building server was deleted")
	}
	if pendingServerErr(&failed, true) != nil || pendingServerErr(&failed, false) == nil {
		t.Fatal("a failed create's row: delete only")
	}
}

// A write on the row of a server still being created answers 409 with Retry-After, as one on a VM still under its build
// name does; the row of a failed create answers 409 without it, and may only be deleted.
func TestPendingServerRowAnswers(t *testing.T) {
	req := pve.CreateServerReq{Name: "web-1"}
	h := &Handler{}
	for _, c := range []struct {
		status, retryAfter string
		deletable          bool
	}{{"BUILD", "10", false}, {"ERROR", "", true}} {
		row := &cloud.CloudResource{Type: cloud.TypeServer, ExternalID: pve.NewBuildName(), Data: pendingServerData(req, c.status, "")}
		w := httptest.NewRecorder()
		if !h.pveAction(w, httptest.NewRequest(http.MethodPost, "/", nil), nil, &Project{ID: "p1"}, nil, row, "STOP", nil) {
			t.Fatalf("%s: the action was not answered", c.status)
		}
		if w.Code != http.StatusConflict || w.Header().Get("Retry-After") != c.retryAfter {
			t.Fatalf("%s: an action answered %d Retry-After %q, want 409 and %q", c.status, w.Code, w.Header().Get("Retry-After"), c.retryAfter)
		}
		err := h.pveDeleteResource(context.Background(), nil, &Project{ID: "p1"}, row, false)
		if (err == nil) != c.deletable {
			t.Fatalf("%s: delete answered %v", c.status, err)
		}
	}
}

// A build runs under its job's lease and stops before another process may take the job: when a renewal finds the lease
// lost, and two thirds of a lease after the last renewal that held, even while a renewal hangs. A shutdown stops it
// too, and the lease is still renewed while it undoes what it made.
func TestWithLease(t *testing.T) {
	const lease = time.Second
	// stops answers how long a build ran before it was stopped.
	stops := func(renew func(context.Context) error) (ran time.Duration) {
		t.Helper()
		began := time.Now()
		err := withLease(context.Background(), lease, renew, func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				ran = time.Since(began)
				if !errors.Is(context.Cause(ctx), durablejobs.ErrLeaseLost) || !durablejobs.LeaseLost(ctx) {
					t.Errorf("the build was stopped with the cause %v, lost %v; want the lost lease", context.Cause(ctx), durablejobs.LeaseLost(ctx))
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
	stops(func(context.Context) error { lost.Add(1); return durablejobs.ErrLeaseLost })
	if lost.Load() != 1 {
		t.Fatalf("%d renewals after the lease was lost", lost.Load())
	}

	var renewed atomic.Int32
	err := withLease(context.Background(), lease, func(context.Context) error { renewed.Add(1); return nil }, func(ctx context.Context) error {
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
	err = withLease(ctx, lease, func(context.Context) error { renewed.Add(1); return nil }, func(ctx context.Context) error {
		stop()
		<-ctx.Done()
		if durablejobs.LeaseLost(ctx) {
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
	_ = withLease(ctx, lease, func(context.Context) error { return durablejobs.ErrLeaseLost }, func(ctx context.Context) error {
		inner, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		stop()
		<-inner.Done()
		time.Sleep(lease) // undoing the build
		if !durablejobs.LeaseLost(inner) {
			t.Error("a stopped build does not hear that its lease is lost")
		}
		return nil
	})
}

// The image check runs within the create's clock. When that clock ends during the check, the create has run out of time:
// that is no cluster that does not answer, for which the job would start again with a new clock.
func TestCloneSourceCheckCutShort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no answer", http.StatusBadGateway) }))
	defer srv.Close()
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	check := (&Handler{}).cloneSourceOK(ps, nil, nil, pve.CreateServerReq{ImageSlug: "debian", TemplateVMID: 9000, TemplateNode: "pve1"})
	var he *httpx.HTTPError
	if err := check(context.Background()); !errors.As(err, &he) || he.Status != http.StatusServiceUnavailable {
		t.Fatalf("a cluster that does not answer: %v, want a 503", err)
	}
	ended, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := check(ended); !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &he) {
		t.Fatalf("a check past the create's clock: %v, want the end of the clock", err)
	}
}
