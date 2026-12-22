//go:build integration

package project

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
)

// The refresh after a portal action reads the server's snapshots and protection best-effort. A failed read used to
// leave the row without them, which now would end them on the bill: the row keeps what it had until a read can tell.
func TestPVEServerRefreshEndsAddonsOnlyOnAGoodRead(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("srv"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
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

	bad, body := "", "" // the read (a path suffix) that goes wrong, and its 200 answer ("": a 500)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bad != "" && strings.HasSuffix(r.URL.Path, bad) {
			if body == "" {
				w.WriteHeader(http.StatusInternalServerError)
			}
			fmt.Fprint(w, body)
			return
		}
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api2/json") {
		case "GET /cluster/resources":
			fmt.Fprint(w, `{"data":[{"id":"qemu/111","type":"qemu","vmid":111,"node":"pve","name":"web","status":"stopped","pool":"pc-p1","template":0,"tags":"proxcloud","maxcpu":2,"maxmem":4294967296,"maxdisk":21474836480}]}`)
		case "GET /nodes/pve/qemu/111/status/current":
			fmt.Fprint(w, `{"data":{"status":"stopped","qmpstatus":"stopped","name":"web","vmid":111}}`)
		case "GET /nodes/pve/qemu/111/config":
			fmt.Fprint(w, `{"data":{"name":"web","tags":"proxcloud","scsi0":"local-lvm:vm-111-disk-0,size=20G"}}`)
		case "GET /nodes/pve/qemu/111/snapshot":
			fmt.Fprint(w, `{"data":[{"name":"current"}]}`)
		case "GET /cluster/replication":
			fmt.Fprint(w, `{"data":[]}`)
		default:
			t.Errorf("reached PVE: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	defer srv.Close()
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{cloud: cloud.NewRepo(db)}
	started := time.Now().UTC().Add(-time.Minute)
	stamp := started.Format(time.RFC3339)
	cr, err := h.cloud.Insert(ctx, &cloud.CloudResource{ServiceID: "svc", ProjectID: "p1", Type: cloud.TypeServer, ExternalID: "111",
		Data: map[string]any{"server": map[string]any{"name": "web", "status": "ACTIVE",
			"snapshots":  map[string]any{"diskGb": 20, "items": []any{map[string]any{"name": "s1", "createdAt": stamp}}},
			"protection": map[string]any{"state": "active", "diskGb": 20, "since": stamp}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, bad, body        string
		snapshots, protections bool // still on the row
		ended                  int
	}{
		{"snapshot read fails", "/snapshot", "", true, false, 1},
		{"snapshot read says nothing", "/snapshot", `{"data":null}`, true, false, 1},
		{"both readable", "", "", false, false, 2},
	} {
		bad, body = step.bad, step.body
		h.pveRefreshServerRow(ctx, ps, &Project{ID: "p1"}, cr)
		checkAddons(t, h, cr.ID, started, step.name, step.snapshots, step.protections, step.ended)
	}

	cr.Data["server"].(map[string]any)["protection"] = map[string]any{"state": "active", "diskGb": 20, "since": time.Now().UTC().Format(time.RFC3339)}
	if cr, err = h.cloud.Insert(ctx, cr); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, bad, body string
		protection      bool
		ended           int
	}{
		{"protection read fails", "/cluster/replication", "", true, 2},
		{"protection read says nothing", "/cluster/replication", `{"data":null}`, true, 2},
		{"protection readable", "", "", false, 3},
	} {
		bad, body = step.bad, step.body
		h.pveRefreshServerRow(ctx, ps, &Project{ID: "p1"}, cr)
		checkAddons(t, h, cr.ID, started, step.name, false, step.protection, step.ended)
	}
}

func checkAddons(t *testing.T, h *Handler, id string, since time.Time, when string, snapshots, protection bool, ended int) {
	t.Helper()
	row, err := h.cloud.FindByID(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("%s: stored row: %v", when, err)
	}
	server, _ := row.Data["server"].(map[string]any)
	if server["status"] != "SHUTOFF" {
		t.Fatalf("%s: the row was not refreshed: %v", when, server)
	}
	if (server["snapshots"] != nil) != snapshots || (server["protection"] != nil) != protection {
		t.Errorf("%s: snapshots %v, protection %v on the row; want %v, %v", when, server["snapshots"], server["protection"], snapshots, protection)
	}
	if got, err := h.cloud.FindArchivedSince(context.Background(), "p1", "svc", since); err != nil || len(got) != ended {
		t.Errorf("%s: %d ended lifetimes on record (%v), want %d", when, len(got), err, ended)
	}
}

// Two requests on one server: a page read (GET of the row, which refreshes it) or a rename loads the row, then a
// snapshot is taken and its own refresh writes it, then the first request writes. The snapshot is still there.
func TestPVEServerLateRowWriteEndsNoSnapshot(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}}
	var during func() // runs while the request waits for Proxmox
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snapshots := strings.HasSuffix(r.URL.Path, "/snapshot")
		if during != nil && (snapshots || r.Method != http.MethodGet) {
			during()
			during = nil
		}
		if snapshots {
			fmt.Fprint(w, `{"data":[{"name":"current"}]}`)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	powerReadHandler(t, ctx, db, h)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		name    string
		request func()
	}{
		{"page read", func() { powerGet(t, h, row.ID) }},
		{"rename", func() {
			cur, err := h.cloud.FindByID(ctx, row.ID)
			if err != nil || cur == nil {
				t.Fatalf("row: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", nil)
			w := httptest.NewRecorder()
			if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, cur, "RENAME", map[string]any{"name": "web2"}) || w.Code != http.StatusOK {
				t.Fatalf("rename: %d %s", w.Code, w.Body.String())
			}
		}},
	} {
		started := time.Now().UTC().Add(time.Duration(i-10) * time.Minute).Truncate(time.Second)
		during = func() {
			cur, err := h.cloud.FindByID(ctx, row.ID)
			if err != nil || cur == nil {
				t.Errorf("row: %v", err)
				return
			}
			cur.Data["server"].(map[string]any)["snapshots"] = map[string]any{"diskGb": 20,
				"items": []any{map[string]any{"name": "s1", "createdAt": started.Format(time.RFC3339)}}}
			if _, err := h.cloud.Insert(ctx, cur); err != nil {
				t.Error(err)
			}
		}
		tc.request()
		if during != nil {
			t.Fatalf("%s: the snapshot was never taken", tc.name)
		}
		got, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil || got == nil {
			t.Fatalf("row: %v", err)
		}
		if live := cloud.ServerAddons(got.Data); len(live) != 1 || !live[0].Started.Equal(started) {
			t.Errorf("%s: snapshots on the row %v, want the one just taken", tc.name, live)
		}
		ended, err := h.cloud.FindArchivedSince(ctx, "p1", "svc", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ended {
			if e.CreatedAt.Equal(started) {
				t.Errorf("%s: the snapshot is on record as ended", tc.name)
			}
		}
	}
}
