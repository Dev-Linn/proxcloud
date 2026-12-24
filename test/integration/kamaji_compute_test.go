//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

func proxmoxRow(id, region string, addresses ...string) pgdoc.M {
	cfg := pgdoc.M{"provider": "proxmox", "region": region, "regions": pgdoc.M{region: pgdoc.M{}}}
	if len(addresses) > 0 {
		cfg["apiUrl"], cfg["apiUrls"] = addresses[0], addresses[1:]
	}
	return pgdoc.M{"_id": id, "name": id, "type": "CLOUD", "status": externalservice.StatusPublic, "config": cfg}
}

func kamajiRow(id, region string, cluster, more pgdoc.M) pgdoc.M {
	cfg := pgdoc.M{"provider": "kamaji", "region": region, "regions": pgdoc.M{region: pgdoc.M{}}, "cluster": cluster}
	for k, v := range more {
		cfg[k] = v
	}
	return pgdoc.M{"_id": id, "name": id, "type": "CLOUD", "status": externalservice.StatusPublic, "config": cfg}
}

func off(row pgdoc.M) pgdoc.M {
	row["status"] = externalservice.StatusDisabled
	return row
}

const addrA, addrB, addrOther = "https://192.0.2.11:8006", "https://192.0.2.21:8006", "https://pve.example.org"

func at(address string) pgdoc.M { return pgdoc.M{"pveApiUrl": address} }

type computeRig struct {
	t     *testing.T
	db    *pgdoc.DB
	svc   *externalservice.Service
	audit *audit.Service
	h     *admin.Handler
}

func newComputeRig(t *testing.T, rows ...pgdoc.M) *computeRig {
	t.Helper()
	r := computeRigOn(t, freshPG(t))
	for _, row := range rows {
		mustInsert(t, r.db, "externalService", row)
	}
	return r
}

func computeRigOn(t *testing.T, db *pgdoc.DB) *computeRig {
	r := &computeRig{t: t, db: db, svc: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k")), audit: audit.NewService(audit.NewRepo(db), slog.Default())}
	r.h = admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, r.audit, r.svc, "r1", "", "")
	return r
}

// names checks which Proxmox provider the Kubernetes provider id names.
func (r *computeRig) names(when, id, want string) {
	r.t.Helper()
	es, err := r.svc.Get(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	if got := es.KamajiConfig().Defaults.ProxmoxServiceID; got != want {
		r.t.Errorf("%s: %s names %q, want %q", when, id, got, want)
	}
}

// fill is what a start of the API does for the providers that name no Proxmox provider.
func (r *computeRig) fill() error {
	_, _, err := r.svc.FillLocations(context.Background(), "r1", nil, r.audit.Log)
	return err
}

// computeEvents are the audit events of a Proxmox provider that ProxCloud wrote on a Kubernetes provider.
var computeEvents = pgdoc.M{"action": audit.ActionUpdate, "resourceType": "EXTERNAL_SERVICE", "changes": pgdoc.M{"$contains": pgdoc.M{"field": "config.cluster.proxmoxServiceId"}}}

// events counts them.
func (r *computeRig) events() int {
	r.t.Helper()
	n, err := r.db.C("auditEvent").Count(context.Background(), computeEvents)
	if err != nil {
		r.t.Fatal(err)
	}
	return int(n)
}

func (r *computeRig) send(method, path, body string) (int, string) {
	router := chi.NewRouter()
	r.h.Routes(router)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{SigV4KeyID: "pk-test"})))
	return w.Code, w.Body.String()
}

func (r *computeRig) call(method, path, body string, want int) string {
	r.t.Helper()
	code, answer := r.send(method, path, body)
	if code != want {
		r.t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, code, answer, want)
	}
	return answer
}

// The Proxmox provider of a Kubernetes provider that names none is written where it is certain: by its installation, by
// the address it holds, by there being one. A provider without an address may serve several and is left alone, equal region
// keys prove nothing, no value is replaced, and a second run finds nothing to do.
func TestKamajiComputeIsNamed(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		rows []pgdoc.M
		want map[string]string
		open int
	}{
		"one Proxmox": {[]pgdoc.M{proxmoxRow("a", "r1", addrA), kamajiRow("k", "other", at(addrOther), nil), kamajiRow("empty", "r1", pgdoc.M{"pveApiUrl": addrA, "proxmoxServiceId": ""}, nil)},
			map[string]string{"k": "a", "empty": "a"}, 0},
		"no Proxmox": {[]pgdoc.M{kamajiRow("k", "r1", at(addrA), nil)}, map[string]string{"k": ""}, 0},
		"the installation": {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrB), kamajiRow("k", "r1", at(addrOther), pgdoc.M{"platformInstallationId": "pi-1"})},
			map[string]string{"k": "b"}, 0},
		"two of one region, the address of one": {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r1", addrB), kamajiRow("k", "r1", at(addrA), nil)}, map[string]string{"k": "a"}, 0},
		"the region of one, the address of the other": {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrB), kamajiRow("k", "r1", at(addrB), nil)},
			map[string]string{"k": "b"}, 0},
		"a further address, written another way": {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrB, addrOther+"/"), kamajiRow("k", "r1", at("https://PVE.example.org/api2/json"), nil)},
			map[string]string{"k": "b"}, 0},
		"one cluster registered twice":                            {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrA), kamajiRow("k", "r1", at(addrA), nil)}, map[string]string{"k": ""}, 1},
		"the region of one, the address of neither":               {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrB), kamajiRow("k", "r2", at(addrOther), nil)}, map[string]string{"k": ""}, 1},
		"a disabled one has the address beside an enabled one":    {[]pgdoc.M{off(proxmoxRow("a", "r1", addrA)), proxmoxRow("b", "r2", addrB), kamajiRow("k", "r1", at(addrA), nil)}, map[string]string{"k": ""}, 1},
		"a disabled registration and an enabled one, one address": {[]pgdoc.M{off(proxmoxRow("a", "r1", addrA)), proxmoxRow("b", "r2", addrB, addrA), kamajiRow("k", "r1", at(addrA), nil)}, map[string]string{"k": "b"}, 0},
		"the only one is disabled":                                {[]pgdoc.M{off(proxmoxRow("a", "r1", addrA)), kamajiRow("k", "r1", at(addrA), nil)}, map[string]string{"k": "a"}, 0},
		"no address, one Proxmox":                                 {[]pgdoc.M{proxmoxRow("a", "r1", addrA), kamajiRow("k", "r1", pgdoc.M{}, nil)}, map[string]string{"k": ""}, 0},
		"no address, two":                                         {[]pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrB), kamajiRow("k", "r1", pgdoc.M{}, nil)}, map[string]string{"k": ""}, 0},
		"named already":                                           {[]pgdoc.M{proxmoxRow("a", "r1", addrA), kamajiRow("k", "r1", pgdoc.M{"pveApiUrl": addrA, "proxmoxServiceId": "gone"}, nil)}, map[string]string{"k": "gone"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newComputeRig(t, c.rows...)
			mustInsert(t, r.db, "platformInstallation", pgdoc.M{"_id": "pi-1", "serviceId": "b"})
			filled := 0
			for id, want := range c.want {
				if want != "" && want != "gone" {
					filled++
				}
				for run := range 2 {
					if err := r.fill(); err != nil {
						t.Fatal(err)
					}
					r.names(fmt.Sprintf("run %d", run), id, want)
				}
			}
			if again, open, err := r.svc.FillLocations(ctx, "r1", nil, nil); err != nil || len(again) != 0 || len(open) != c.open {
				t.Errorf("a further run writes %+v and leaves %v open (%v), want the %d nobody can tell", again, open, err, c.open)
			}
			if got := r.events(); got != filled {
				t.Errorf("%d audit events, want one for each of the %d rows filled", got, filled)
			}
		})
	}
}

// A further Proxmox provider that has the address of a Kubernetes provider: that one is named, not the only one there was,
// and neither of them while the new one is disabled.
func TestKamajiComputeBesideANewcomer(t *testing.T) {
	r := newComputeRig(t, proxmoxRow("a", "r1", addrA), kamajiRow("k", "r1", at(addrB), nil))
	joining := &externalservice.ExternalService{ID: "b", Config: proxmoxRow("b", "r2", addrB)["config"].(pgdoc.M)}
	for status, want := range map[string]string{externalservice.StatusDisabled: "", externalservice.StatusPublic: "b"} {
		if _, err := r.db.C("externalService").SetByID(t.Context(), "k", pgdoc.M{"config.cluster.proxmoxServiceId": ""}, nil); err != nil {
			t.Fatal(err)
		}
		joining.Status = status
		if _, _, err := r.svc.FillLocations(t.Context(), "r1", joining, r.audit.Log); err != nil {
			t.Fatal(err)
		}
		r.names(status, "k", want)
	}
}

// A name goes in with its audit event or not at all: while the event cannot be stored nothing is, and the next start does both.
func TestKamajiComputeIsNamedWithItsEvent(t *testing.T) {
	ctx := context.Background()
	r := newComputeRig(t, proxmoxRow("a", "r1", addrA), kamajiRow("k", "r1", at(addrA), nil))
	if err := r.db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := r.db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE "auditEvent" ADD CONSTRAINT full_disk CHECK (doc->>'resourceType' <> 'EXTERNAL_SERVICE')`)
	if err := r.fill(); err == nil {
		t.Error("the fill does not say that its event was not stored")
	}
	r.names("without its event", "k", "")
	exec(`ALTER TABLE "auditEvent" DROP CONSTRAINT full_disk`)
	for range 2 {
		if err := r.fill(); err != nil {
			t.Fatal(err)
		}
	}
	if r.names("the next start", "k", "a"); r.events() != 1 {
		t.Errorf("%d audit events, want 1", r.events())
	}
}

// Through the API: the second Proxmox provider writes the first one down before it is stored; a save from a page that was
// opened before keeps it; a name that is no Proxmox provider is refused; a provider that is named cannot be deleted.
func TestKamajiComputeOnProviderSaves(t *testing.T) {
	ctx := context.Background()
	r := newComputeRig(t, proxmoxRow("a", "r1", addrA), kamajiRow("k", "r1", at(addrOther), nil), kamajiRow("k-b", "r1", at(addrB), nil))
	id := func(name string) string {
		t.Helper()
		var row struct {
			ID string `json:"id"`
		}
		if found, err := r.db.C("externalService").FindOne(ctx, pgdoc.M{"name": name}, &row); err != nil || !found {
			t.Fatal(name, found, err)
		}
		return row.ID
	}
	// Nobody answers at these addresses, so the operator says that it is another cluster.
	r.call(http.MethodPost, "/admin/service", `{"name":"second","differentCluster":true,"config":{"provider":"proxmox","region":"r2","regions":{"r2":{}},"apiUrl":"`+addrB+`"}}`, http.StatusOK)
	r.names("after the second Proxmox provider", "k", "a")
	r.names("the one that waited for the second", "k-b", id("second"))
	r.call(http.MethodDelete, "/admin/service/k-b", "", http.StatusOK)

	r.call(http.MethodPut, "/admin/service/k", `{"config":{"cluster":{"pveApiUrl":"`+addrOther+`","dnsZone":"b.example"}}}`, http.StatusOK)
	r.names("after a save that does not say", "k", "a")
	for value, want := range map[string]string{`"k"`: "is not a Proxmox provider", `"nothere"`: "cannot be read", `5`: "must be the id of a Proxmox provider", `null`: "must be the id of a Proxmox provider"} {
		if body := r.call(http.MethodPut, "/admin/service/k", `{"config":{"cluster":{"proxmoxServiceId":`+value+`}}}`, http.StatusBadRequest); !strings.Contains(body, want) {
			t.Errorf("a save that names %s: %s", value, body)
		}
		if body := r.call(http.MethodPost, "/admin/service", `{"name":"refused","config":{"provider":"kamaji","region":"r9","regions":{"r9":{}},"cluster":{"pveApiUrl":"`+addrA+`","proxmoxServiceId":`+value+`}}}`, http.StatusBadRequest); !strings.Contains(body, want) {
			t.Errorf("a new provider that names %s: %s", value, body)
		}
	}
	r.names("after the refused saves", "k", "a")

	if body := r.call(http.MethodDelete, "/admin/service/a", "", http.StatusBadRequest); !strings.Contains(body, "in use for some providers: k.") {
		t.Errorf("the delete of a provider that is named: %s", body)
	}
	r.call(http.MethodPut, "/admin/service/k", `{"config":{"cluster":{"proxmoxServiceId":""}}}`, http.StatusOK)
	r.names("after a save that takes it away", "k", "")
	r.call(http.MethodDelete, "/admin/service/a", "", http.StatusOK)

	// A new Kubernetes provider is stored with it where that is certain.
	late := `{"name":%q,"config":{"provider":"kamaji","region":"r9","regions":{"r9":{}},"cluster":{"dnsZone":"c.example","pveApiUrl":%q}}}`
	r.call(http.MethodPost, "/admin/service", fmt.Sprintf(late, "late", addrOther), http.StatusOK)
	r.names("a new provider", id("late"), id("second"))
	r.call(http.MethodPost, "/admin/service", fmt.Sprintf(late, "for several", ""), http.StatusOK)
	r.names("a new provider without an address", id("for several"), "")
}

// Saves, deletes and the fill that cross each other. The row of the Kubernetes provider k is locked by another write while
// the first call runs into it, so the second one comes between what the first has checked and what it writes.
func TestKamajiComputeWritesCross(t *testing.T) {
	ctx := context.Background()
	// crossed runs first and then second while the row is locked, commits what the lock's holder sets, and answers their codes.
	crossed := func(r *computeRig, holder pgdoc.M, first, second func() int) (int, int) {
		t.Helper()
		waiting := func(done chan int, n int) { // until the call answers, or n statements wait for a lock
			t.Helper()
			for deadline := time.Now().Add(20 * time.Second); len(done) == 0; time.Sleep(10 * time.Millisecond) {
				var got int
				if err := r.db.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got >= n {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d statements wait, want %d", got, n)
				}
			}
		}
		one, two := make(chan int, 1), make(chan int, 1)
		if err := r.db.WithTx(ctx, func(tx context.Context) error {
			var row pgdoc.M
			if _, err := r.db.C("externalService").GetForUpdate(tx, "k", &row); err != nil {
				return err
			}
			go func() { one <- first() }()
			waiting(one, 1)
			if second != nil {
				go func() { two <- second() }()
				waiting(two, 2)
			}
			if holder == nil {
				return nil
			}
			_, err := r.db.C("externalService").SetByID(tx, "k", holder, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if second == nil {
			return <-one, 0
		}
		return <-one, <-two
	}
	put := func(r *computeRig, body string) func() int {
		return func() int { code, _ := r.send(http.MethodPut, "/admin/service/k", body); return code }
	}
	remove := func(r *computeRig) func() int {
		return func() int { code, _ := r.send(http.MethodDelete, "/admin/service/b", ""); return code }
	}
	proxmox := []pgdoc.M{proxmoxRow("a", "r1", addrA), proxmoxRow("b", "r2", addrB)}

	t.Run("a save that names a provider being deleted", func(t *testing.T) {
		r := newComputeRig(t, append(proxmox, kamajiRow("k", "r1", pgdoc.M{"proxmoxServiceId": "a"}, nil))...)
		if saved, deleted := crossed(r, nil, put(r, `{"config":{"cluster":{"proxmoxServiceId":"b"}}}`), remove(r)); saved != http.StatusOK || deleted != http.StatusBadRequest {
			t.Errorf("the save answers %d, the delete %d: want 200 and 400", saved, deleted)
		}
		r.names("after both", "k", "b")
	})
	t.Run("the fill with a provider being deleted", func(t *testing.T) {
		r := newComputeRig(t, append(proxmox, kamajiRow("k", "r1", at(addrB), nil))...)
		fill := func() int {
			if err := r.fill(); err != nil {
				t.Error(err)
			}
			return 0
		}
		if _, deleted := crossed(r, nil, fill, remove(r)); deleted != http.StatusBadRequest {
			t.Errorf("the delete answers %d, want 400", deleted)
		}
		r.names("after both", "k", "b")
	})
	t.Run("a new name beside another address", func(t *testing.T) {
		// The save writes the address it has read, so the name of that one goes with it.
		r := newComputeRig(t, append(proxmox, kamajiRow("k", "r1", pgdoc.M{"pveApiUrl": addrA, "proxmoxServiceId": "a"}, nil))...)
		moved := pgdoc.M{"config.cluster.proxmoxServiceId": "b", "config.cluster.pveApiUrl": addrB}
		if code, _ := crossed(r, moved, put(r, `{"name":"renamed"}`), nil); code != http.StatusOK {
			t.Fatalf("the save: %d", code)
		}
		es, err := r.svc.Get(ctx, "k")
		if err != nil {
			t.Fatal(err)
		}
		if d := es.KamajiConfig().Defaults; d.PVEAPIURL != addrA || d.ProxmoxServiceID != "a" {
			t.Errorf("the address of %s beside the name %s", d.PVEAPIURL, d.ProxmoxServiceID)
		}
	})
	// A save that is not about it does not put back what it read before another one was committed.
	for name, c := range map[string]struct{ was, body string }{
		"a new name beside another choice":   {"a", `{"name":"renamed"}`},
		"a new name beside the first choice": {"", `{"name":"renamed"}`},
		"a cluster block without the key":    {"a", `{"name":"renamed","config":{"cluster":{"dnsZone":"b.example"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newComputeRig(t, append(proxmox, kamajiRow("k", "r1", pgdoc.M{"proxmoxServiceId": c.was}, nil))...)
			if code, _ := crossed(r, pgdoc.M{"config.cluster.proxmoxServiceId": "b"}, put(r, c.body), nil); code != http.StatusOK {
				t.Fatalf("the save: %d", code)
			}
			r.names("after both", "k", "b")
			if es, err := r.svc.Get(ctx, "k"); err != nil || es.Name != "renamed" {
				t.Errorf("the save itself: %+v %v", es, err)
			}
		})
	}
}

// second registers a second Proxmox provider, pve-b, with a network of the project that has the same name as the one on pve.
func (r *scaleRig) second() {
	r.t.Helper()
	b := proxmoxRow("pve-b", "r1", addrB)
	b["config"].(pgdoc.M)["storageProfiles"] = pgdoc.M{"fast": pgdoc.M{"storages": pgdoc.M{"*": "nvme-u2"}}}
	mustInsert(r.t, r.db, "externalService", b)
	mustInsert(r.t, r.db, "cloudResource", pgdoc.M{"_id": "net-b", "serviceId": "pve-b", "projectId": "p1", "type": cloud.TypeNetwork, "externalId": "v1",
		"data": pgdoc.M{"network": pgdoc.M{"vnet": "v1", "zone": "pc"}}})
}

// asks has the rig note which Proxmox providers a call reaches.
func (r *scaleRig) asks(of func(*externalservice.ExternalService) (*pve.Service, error)) (took func() string) {
	var mu sync.Mutex
	var asked []string
	r.h.SetProxmox(func(es *externalservice.ExternalService) (*pve.Service, error) {
		mu.Lock()
		if !slices.Contains(asked, es.ID) {
			asked = append(asked, es.ID)
		}
		mu.Unlock()
		return of(es)
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(asked, ",")
		asked = nil
		return out
	}
}

// A project with two Proxmox providers of one region key. A new cluster goes on the one the Kubernetes provider names, or
// is refused while it names none; every change of a cluster goes to the Proxmox recorded at its create, whatever the
// project got first and whatever the provider names by now; a record that cannot be read stops the change.
func TestClusterKeepsItsOwnProxmox(t *testing.T) {
	for _, order := range [][]string{{"pve-b", "pve"}, {"pve", "pve-b"}} {
		t.Run(strings.Join(order, " first, then "), func(t *testing.T) {
			ctx := context.Background()
			r := newScaleRig(t, pgdoc.M{"servers": 30})
			r.pve2 = true
			took := r.asks(r.proxmox)
			r.second()
			attach := func(ids ...string) {
				t.Helper()
				services := []any{pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"}}
				for _, id := range ids {
					services = append(services, pgdoc.M{"serviceId": id, "provider": "proxmox", "region": "r1", "pool": "pc-p1"})
				}
				r.set("project", "p1", pgdoc.M{"services": services})
			}
			name := func(id string) {
				t.Helper()
				r.set("externalService", "k8s", pgdoc.M{"config.cluster.proxmoxServiceId": id})
			}
			fixed := func(n int) string {
				return fmt.Sprintf(`{"name":"workers","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}`, n)
			}
			location := func() string {
				t.Helper()
				code, body := r.call(http.MethodGet, "/project/p1/resource-types", "")
				if code != http.StatusOK {
					t.Fatalf("resource types: %d %s", code, body)
				}
				_, after, _ := strings.Cut(body, `"computeServiceId":"`)
				id, _, _ := strings.Cut(after, `"`)
				return id
			}
			// Without an address of its own the Kubernetes provider takes the one of the Proxmox it is put on, so the first
			// attached is as good as any and nobody has to choose.
			attach(order...)
			if _, _, code, body := r.make("follows", fixed(1)); code != http.StatusOK || took() != order[0] {
				t.Fatalf("a cluster of a provider without an address: %d %s", code, body)
			}
			clear(r.kube.apps)
			// With one it belongs to the Proxmox that answers there; here nobody lists it.
			r.set("externalService", "k8s", pgdoc.M{"config.cluster.pveApiUrl": addrOther})
			r.set("externalService", "k8s", pgdoc.M{"config.services": pgdoc.M{"kubernetes": pgdoc.M{"r1": true}}, "config.regions": pgdoc.M{"r1": pgdoc.M{}},
				"config.cluster.versions": pgdoc.M{"1.35.10": "pve1=9200", "1.36.6": "pve2=9201"}})
			if _, _, code, body := r.make("guess", fixed(1)); code != http.StatusConflict || !strings.Contains(body, "several Proxmox locations") {
				t.Fatalf("a cluster while nothing says where: %d %s", code, body)
			}
			if got := took(); got != "" || len(r.kube.apps) != 0 || location() != "" {
				t.Errorf("the refused create reached %q and left %d clusters, the location names %q", got, len(r.kube.apps), location())
			}
			// A server of the project is made as before.
			if key := r.overQuota(); key != "" {
				t.Errorf("a server beside the open question: refused for %s", key)
			}
			// One of them answers at the address: nobody has to choose.
			r.set("externalService", "pve", pgdoc.M{"config.apiUrl": addrOther})
			if got := location(); got != "pve" {
				t.Errorf("the location of the address names %q, want pve", got)
			}
			r.set("externalService", "pve", pgdoc.M{"config.apiUrl": addrA})
			name("pve")
			if got := location(); got != "pve" {
				t.Errorf("the location names %q, want pve", got)
			}
			took()
			rowID, id, code, body := r.make("a", scaled("s2-medium", 1, 3))
			if code != http.StatusOK {
				t.Fatalf("a cluster on the named provider: %d %s", code, body)
			}
			if got := took(); got != "pve" {
				t.Errorf("the create reached %q, want pve", got)
			}

			upgrade := func(version string) (int, string) {
				return r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", fmt.Sprintf(`{"action":"UPGRADE","data":{"version":%q}}`, version))
			}
			firewall := func() error {
				es := &externalservice.ExternalService{Config: map[string]any{"provider": "kamaji"}}
				_, err := r.h.ClusterWorkerFirewall(ctx, kamaji.NewWithAPI(r.kube, es.KamajiConfig(), "k8s"), id)
				return err
			}

			// Nobody can read the record: nothing is changed.
			before := fmt.Sprint(r.values(id))
			r.kube.secretsErr = errors.New("the API server does not answer")
			if code, body := r.edit(rowID, scaled("s2-medium", 1, 4)); code != http.StatusBadGateway {
				t.Errorf("an edit without the record: %d %s", code, body)
			}
			if code, body := upgrade("1.36.6"); code != http.StatusBadGateway {
				t.Errorf("an upgrade without the record: %d %s", code, body)
			}
			if err := firewall(); err == nil {
				t.Error("the worker firewall was read without the record")
			}
			if got := took(); got != "" || fmt.Sprint(r.values(id)) != before {
				t.Errorf("without the record %q was reached, the values are %v", got, r.values(id))
			}
			r.kube.secretsErr = nil

			// The provider names the other one by now, and after that none.
			for i, now := range []string{"pve-b", ""} {
				name(now)
				if code, body := r.edit(rowID, scaled("s2-medium", 1, 4+i)); code != http.StatusOK {
					t.Fatalf("an edit while the provider names %q: %d %s", now, code, body)
				}
				if got := took(); got != "pve" {
					t.Errorf("an edit while the provider names %q reached %q, want pve", now, got)
				}
				_ = firewall() // the fake has no firewall to read
				if got := took(); got != "pve" {
					t.Errorf("the worker firewall while the provider names %q reached %q, want pve", now, got)
				}
			}
			// The provider names none: the upgrade goes on, and the quota of a server still counts the room the cluster holds.
			if code, body := upgrade("1.36.6"); code != http.StatusOK {
				t.Fatalf("the upgrade: %d %s", code, body)
			}
			if got := took(); got != "pve" {
				t.Errorf("the upgrade reached %q, want pve", got)
			}
			if body := r.server("s2-medium"); strings.Contains(body, "Quota") || strings.Contains(body, "several Proxmox") {
				t.Errorf("a server beside a cluster that autoscales: %s", body)
			}
			took()

			// One of the two records is lost: the other one counts, not what the provider names. Two that differ stop the change.
			own, marker := kamaji.CloudSecretName(id), kamaji.MarkerSecretName(id)
			record := r.kube.records[own]
			name("pve-b")
			for i, lost := range []string{own, marker} {
				delete(r.kube.records, lost)
				if code, body := r.edit(rowID, scaled("s2-medium", 1, 6+i)); code != http.StatusOK || took() != "pve" {
					t.Errorf("without the Secret %s: %d %s", lost, code, body)
				}
				r.kube.records[lost] = record
			}
			r.kube.records[own] = map[string]string{"proxcloud.io/compute-service": "pve-b"}
			if code, body := upgrade("1.36.6"); code != http.StatusConflict || !strings.Contains(body, "do not agree") || took() != "" {
				t.Errorf("two records that differ: %d %s", code, body)
			}
			// The recorded provider is not registered any more.
			r.kube.records[own], r.kube.records[marker] = map[string]string{"proxcloud.io/compute-service": "removed"}, nil
			if code, body := r.edit(rowID, scaled("s2-medium", 1, 5)); code != http.StatusConflict || !strings.Contains(body, "not registered any more") || took() != "" {
				t.Errorf("a record of a removed provider: %d %s", code, body)
			}

			// A cluster from before the record: what the provider names, then the only one of the project, else nobody guesses.
			delete(r.kube.records, own)
			delete(r.kube.records, marker)
			name("pve")
			if code, body := r.edit(rowID, scaled("s2-medium", 1, 8)); code != http.StatusOK || took() != "pve" {
				t.Errorf("no record, the provider names pve: %d %s", code, body)
			}
			name("")
			if code, body := r.edit(rowID, scaled("s2-medium", 1, 9)); code != http.StatusConflict || !strings.Contains(body, "several Proxmox locations") || took() != "" {
				t.Errorf("no record and nothing named: %d %s", code, body)
			}
			attach("pve")
			if code, body := r.edit(rowID, scaled("s2-medium", 1, 9)); code != http.StatusOK || took() != "pve" {
				t.Errorf("no record, one Proxmox: %d %s", code, body)
			}
			// One provider that cannot be read may be a second Proxmox: that is not one Proxmox. One that is gone is.
			attach("pve", "no id")
			if _, _, code, body := r.make("unread", fixed(1)); code == http.StatusOK || took() != "" {
				t.Errorf("a cluster while a provider cannot be read: %d %s", code, body)
			}
			attach("pve", "removed")
			if _, _, code, body := r.make("removed", fixed(1)); code != http.StatusOK || took() != "pve" {
				t.Errorf("a cluster beside a binding to a removed provider: %d %s", code, body)
			}
		})
	}
}

// An upgrade on a chart that places no workers does not need the Proxmox provider for them, and is refused all the same
// while it is not known which one the cluster is on.
func TestUpgradeOnAnOldChartNeedsTheProxmox(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 10})
	r.pin("0.1.12")
	mustInsert(t, r.db, "externalService", proxmoxRow("pve-b", "r1", addrB))
	r.set("project", "p1", pgdoc.M{"services": []any{pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"},
		pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1"}, pgdoc.M{"serviceId": "pve-b", "provider": "proxmox", "region": "r1"}}})
	r.set("externalService", "k8s", pgdoc.M{"config.cluster": pgdoc.M{"versions": pgdoc.M{"1.35.10": "pve1=9200", "1.36.6": "pve1=9200"}, "pveApiUrl": addrOther, "proxmoxServiceId": "pve"}})
	rowID, id, code, body := r.make("old", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	upgrade := func() (int, string) {
		return r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", `{"action":"UPGRADE","data":{"version":"1.36.6"}}`)
	}
	clear(r.kube.records)
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.proxmoxServiceId": ""})
	if code, body := upgrade(); code != http.StatusConflict || !strings.Contains(body, "several Proxmox locations") || r.values(id)["kubernetesVersion"] != "1.35.10" {
		t.Errorf("no record, nothing named: %d %s, the cluster is on %v", code, body, r.values(id)["kubernetesVersion"])
	}
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.proxmoxServiceId": "pve"})
	if code, body := upgrade(); code != http.StatusOK || r.values(id)["kubernetesVersion"] != "1.36.6" {
		t.Errorf("the provider names one: %d %s, the cluster is on %v", code, body, r.values(id)["kubernetesVersion"])
	}
}

// The operator names another Proxmox provider while a create waits for the place lock of the one before. That lock says
// nothing about the room on the other, so nothing is made; again it goes there.
func TestCreateHoldsTheLockOfItsProxmox(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 10})
	took := r.asks(r.proxmox)
	r.second()
	r.set("project", "p1", pgdoc.M{"services": []any{pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"},
		pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1", "pool": "pc-p1"}, pgdoc.M{"serviceId": "pve-b", "provider": "proxmox", "region": "r1", "pool": "pc-p1"}}})
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.proxmoxServiceId": "pve"})
	reads := 0
	r.h.SetKamaji(func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		if reads++; reads == 2 { // the read before the lock: what it has seen is pve
			r.set("externalService", "k8s", pgdoc.M{"config.cluster.proxmoxServiceId": "pve-b"})
		}
		return kamaji.NewWithAPI(r.kube, es.KamajiConfig(), es.ID), nil
	})
	const group = `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`
	if _, _, code, body := r.make("moved", group); code != http.StatusConflict || !strings.Contains(body, "has just been changed") || len(r.kube.apps) != 0 || took() != "" {
		t.Errorf("a create while the provider changes: %d %s, %d clusters", code, body, len(r.kube.apps))
	}
	if _, _, code, body := r.make("again", group); code != http.StatusOK || took() != "pve-b" {
		t.Errorf("again: %d %s", code, body)
	}
}

// providers is the operator's side of the rig, on the same database.
func (r *scaleRig) providers() *computeRig { return computeRigOn(r.t, r.db) }

// attach gives the project the Kubernetes provider and these Proxmox providers, in this order.
func (r *scaleRig) attach(ids ...string) {
	r.t.Helper()
	services := []any{pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"}}
	for _, id := range ids {
		services = append(services, pgdoc.M{"serviceId": id, "provider": "proxmox", "region": "r1", "pool": "pc-p1"})
	}
	r.set("project", "p1", pgdoc.M{"services": services})
}

// lands makes a cluster of one worker in a project on these Proxmox providers and checks that its tokens, its record and
// the address it got are of one Proxmox.
func (r *scaleRig) lands(when string, on []string, provider, address string) {
	r.t.Helper()
	r.attach(on...)
	took := r.asks(r.proxmox)
	_, id, code, body := r.make("c", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`)
	if code != http.StatusOK {
		r.t.Errorf("%s, a project on %v: %d %s", when, on, code, body)
		return
	}
	own := kamaji.CloudSecretName(id)
	record, url, reached := r.kube.records[own]["proxcloud.io/compute-service"], r.kube.secrets[own]["url"], took()
	if record != provider || reached != provider || url != address {
		r.t.Errorf("%s, a project on %v: tokens of %q, record %q, address %q; want %s and %s", when, on, reached, record, url, provider, address)
	}
	clear(r.kube.apps)
}

// refuses checks that a create in a project on these Proxmox providers is refused before anything was made.
func (r *scaleRig) refuses(when string, on []string, status int, text string) {
	r.t.Helper()
	r.attach(on...)
	took := r.asks(r.proxmox)
	if _, _, code, body := r.make("c", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`); code != status || !strings.Contains(body, text) || took() != "" || len(r.kube.apps) != 0 {
		r.t.Errorf("%s, a project on %v: %d %s, want %d %q", when, on, code, body, status, text)
	}
}

const noneForWorkers = "no Proxmox service for the worker nodes of the Kubernetes service. Ask the platform operator"

// The operator moves a Kubernetes provider to the address of another Proxmox. The name ProxCloud wrote for the old address
// goes with it, though the provider form neither shows nor sends it: a cluster never gets tokens of one Proxmox and the
// address of the other.
func TestKamajiComputeFollowsTheAddress(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 30})
	r.second()
	r.set("externalService", "pve", pgdoc.M{"config.apiUrl": addrA})
	r.set("externalService", "pve-b", pgdoc.M{"config.network": pgdoc.M{"zones": pgdoc.M{"pc": pgdoc.M{}}, "publicNetworks": []any{
		pgdoc.M{"id": "vmbr9", "cidr": "203.0.113.0/24", "gateway": "203.0.113.1", "ranges": []any{"203.0.113.10-203.0.113.20"}}}}})
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.pveApiUrl": addrA})
	op := r.providers()
	save := func(address, more string) string {
		t.Helper()
		return op.call(http.MethodPut, "/admin/service/k8s", fmt.Sprintf(`{"config":{"cluster":{"versions":{"1.35.10":"pve1=9200"},"pveApiUrl":%q%s}}}`, address, more), http.StatusOK)
	}
	both, a, b := []string{"pve", "pve-b"}, []string{"pve"}, []string{"pve-b"}
	if err := op.fill(); err != nil {
		t.Fatal(err)
	}
	op.names("after the first start", "k8s", "pve")
	r.lands("before the change", both, "pve", addrA)

	// The balancer's network in the same save is looked for on the provider of the new address.
	if body := save(addrB, `,"loadBalancer":{"publicNetworkId":"vmbr9","flavorId":"s2-medium"}`); !strings.Contains(body, `"proxmoxServiceId":"pve-b"`) {
		t.Errorf("the answer of the save does not have the new name: %s", body)
	}
	op.names("the address of the other", "k8s", "pve-b")
	var events []struct {
		Changes []audit.PropertyChange `json:"changes"`
	}
	if err := r.db.C("auditEvent").Find(ctx, computeEvents, &events); err != nil || len(events) != 2 ||
		!slices.ContainsFunc(events, func(e struct {
			Changes []audit.PropertyChange `json:"changes"`
		}) bool {
			return len(e.Changes) == 1 && e.Changes[0].OldValue == "pve" && e.Changes[0].NewValue == "pve-b"
		}) {
		t.Errorf("the events of the two names: %v %+v", err, events)
	}
	r.lands("after the change", both, "pve-b", addrB)
	r.lands("after the change", b, "pve-b", addrB)
	r.refuses("after the change", a, http.StatusBadRequest, noneForWorkers)

	// The whole block sent back with the name it was read with is not a choice, and the same address in other letters no change.
	save(addrA+"/", `,"proxmoxServiceId":"pve-b"`)
	op.names("the block as it was read, with another address", "k8s", "pve")
	save(addrOther, `,"proxmoxServiceId":"pve-b"`)
	op.names("a choice beside another address", "k8s", "pve-b")
	save(strings.ToUpper(addrOther)+"/", "")
	op.names("the same address in other letters", "k8s", "pve-b")

	// An address that nobody lists leaves the question open, and says so.
	if body := save("https://192.0.2.99:8006", ""); !strings.Contains(body, "config.cluster.proxmoxServiceId is not set") {
		t.Errorf("no note in the answer: %s", body)
	}
	op.names("an address nobody lists", "k8s", "")
	r.refuses("an address nobody lists", both, http.StatusConflict, "several Proxmox locations")
	save(addrB, "")
	op.names("an address again", "k8s", "pve-b")
	save("", "")
	op.names("no address", "k8s", "")

	// A Proxmox provider that is registered or edited later may take the address of a Kubernetes provider that names
	// another one. The one that has the address counts, and the page says it.
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.pveApiUrl": addrB, "config.cluster.proxmoxServiceId": "pve"})
	r.lands("named and address differ", both, "pve-b", addrB)
	r.lands("named and address differ", b, "pve-b", addrB)
	r.refuses("named and address differ", a, http.StatusBadRequest, noneForWorkers)
	const note = "names pve, but config.cluster.pveApiUrl is an address of pve-b"
	if body := op.call(http.MethodGet, "/admin/service/k8s", "", http.StatusOK); !strings.Contains(body, note) {
		t.Errorf("no note about the two: %s", body)
	}
	// Named or not: an address of a Proxmox the project does not have.
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.proxmoxServiceId": ""})
	r.refuses("nothing named", a, http.StatusBadRequest, noneForWorkers)
	// The installation of the Kubernetes provider runs on the named one through that address: it is the same Proxmox.
	mustInsert(t, r.db, "platformInstallation", pgdoc.M{"_id": "pi-1", "serviceId": "pve"})
	r.set("externalService", "k8s", pgdoc.M{"config.platformInstallationId": "pi-1", "config.cluster.proxmoxServiceId": "pve"})
	r.lands("the installation is on the named one", a, "pve", addrB)
	if body := op.call(http.MethodGet, "/admin/service/k8s", "", http.StatusOK); strings.Contains(body, note) {
		t.Errorf("a note about the provider of the installation: %s", body)
	}
}

// One Proxmox cluster may be registered twice. A project on the second registration alone keeps its cluster creates when
// the first start after the update names the first one, by the installation or by hand, and its quota keeps their room.
func TestKamajiComputeOfAClusterRegisteredTwice(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 30})
	r.second()
	for _, id := range []string{"pve", "pve-b"} {
		r.set("externalService", id, pgdoc.M{"config.apiUrl": addrA})
	}
	mustInsert(t, r.db, "platformInstallation", pgdoc.M{"_id": "pi-1", "serviceId": "pve-b"})
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.pveApiUrl": addrA, "config.platformInstallationId": "pi-1"})
	op := r.providers()
	r.lands("before the update", []string{"pve"}, "pve", addrA)
	if err := op.fill(); err != nil {
		t.Fatal(err)
	}
	op.names("after the first start", "k8s", "pve-b")
	r.lands("after the update", []string{"pve"}, "pve", addrA)
	r.lands("after the update", []string{"pve-b"}, "pve-b", addrA)
	r.lands("after the update", []string{"pve", "pve-b"}, "pve-b", addrA)

	// The room an autoscaled cluster may grow into is held on the registration it is on.
	r.attach("pve")
	if _, _, code, body := r.make("grows", scaled("s2-medium", 1, 3)); code != http.StatusOK {
		t.Fatalf("a cluster that autoscales: %d %s", code, body)
	}
	r.quota(pgdoc.M{"servers": 3})
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a server beside a cluster that may take the whole quota: refused for %q", key)
	}
}

// The same, with a pveApiUrl that neither registration lists: a name that only the management cluster uses. The first start
// names the provider of the installation, so a project on the other registration can create no cluster. The provider's page
// says so, and what it says is the remedy, also under the check that finds the two to be one cluster.
func TestKamajiAddressNobodyLists(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 30})
	r.second()
	forwarded := ""
	for i, id := range []string{"pve", "pve-b", ""} {
		url := newMemberPVE(t, 0, "n1=192.0.2.1", "n2=192.0.2.2").url
		if i == 2 {
			forwarded = url
			break
		}
		r.set("externalService", id, pgdoc.M{"config.apiUrl": url, "config.tokenId": "t@pve!t", "secret": pgdoc.M{"tokenSecret": textcrypt.New("k").Encrypt("s")}})
	}
	mustInsert(t, r.db, "platformInstallation", pgdoc.M{"_id": "pi-1", "serviceId": "pve"})
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.pveApiUrl": forwarded, "config.platformInstallationId": "pi-1"})
	op := r.providers()
	r.lands("before the update", []string{"pve-b"}, "pve-b", forwarded)
	if err := op.fill(); err != nil {
		t.Fatal(err)
	}
	op.names("after the first start", "k8s", "pve")
	r.lands("after the update", []string{"pve"}, "pve", forwarded)
	r.refuses("after the update", []string{"pve-b"}, http.StatusBadRequest, noneForWorkers)
	noted := func(want bool) {
		t.Helper()
		const note = "config.cluster.pveApiUrl is an address of no Proxmox provider: new clusters go on pve,"
		if body := op.call(http.MethodGet, "/admin/service/k8s", "", http.StatusOK); strings.Contains(body, note) != want {
			t.Errorf("a note that nobody lists the address: want %v in %s", want, body)
		}
	}
	noted(true)

	op.call(http.MethodPut, "/admin/service/pve-b", fmt.Sprintf(`{"config":{"apiUrls":[%q]}}`, forwarded), http.StatusOK)
	noted(false)
	r.lands("after the address is added", []string{"pve-b"}, "pve-b", forwarded)
	r.lands("after the address is added", []string{"pve"}, "pve", forwarded)

	// The only Proxmox provider holds every cluster, whatever it lists.
	op.call(http.MethodPut, "/admin/service/pve-b", `{"config":{"apiUrls":[]}}`, http.StatusOK)
	noted(true)
	if _, err := r.db.C("externalService").DeleteByID(context.Background(), "pve-b"); err != nil {
		t.Fatal(err)
	}
	noted(false)
}
