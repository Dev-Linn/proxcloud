//go:build integration

package admin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// F2-b of the rc.1 drill, the operator's side: a save of a sandbox provider hands the project handler its functions
// block as it was and as it is now (SetFunctionFloors), after the save is stored, so the functions whose floor it
// lowers have the lowering on record. A refused save and another provider kind hand nothing.
func TestProviderSaveHandsOverTheFunctionFloors(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("admin"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pgc) })
	dsn, _ := pgc.ConnectionString(ctx, "sslmode=disable")
	db, err := pgdoc.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(ctx) })
	if err := db.C(externalServiceCollection).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := &Handler{repo: NewRepo(db)}
	type handed struct {
		id        string
		was, next sandbox.FunctionsConfig
		stored    int // the provider's minInstances in the store when it was handed over
	}
	var got []handed
	// The strip of public marks a save takes away: handed the provider after the save was stored.
	var marked []string
	h.SetFunctionMarks(func(ctx context.Context, id string) error {
		doc, err := h.repo.FindDoc(ctx, externalServiceCollection, id)
		if err != nil {
			return err
		}
		f, _ := functionsBlock(doc)
		marked = append(marked, fmt.Sprintf("%s public=%v", id, f.Public.Enabled))
		return nil
	})
	h.SetFunctionFloors(func(ctx context.Context, id string, was, next sandbox.FunctionsConfig) error {
		doc, err := h.repo.FindDoc(ctx, externalServiceCollection, id)
		if err != nil {
			return err
		}
		f, _ := functionsBlock(doc)
		got = append(got, handed{id, was, next, f.MinInstances})
		return nil
	})
	for _, doc := range []pgdoc.M{
		{"_id": "sbx", "name": "s", "status": "DISABLED", "config": map[string]any{"provider": "sandbox", "sandbox": map[string]any{
			"domain": "fn.example", "functions": map[string]any{"enabled": false, "minInstances": 1, "maxMinInstances": 1}}}},
		{"_id": "pve", "name": "p", "status": "DISABLED", "config": map[string]any{"provider": "proxmox"}},
	} {
		if err := h.repo.InsertDocKeepID(ctx, externalServiceCollection, doc); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	r.Put("/service/{id}", h.externalServiceUpdate)
	rc := httpx.WithRC(ctx, &httpx.RequestContext{SigV4KeyID: "pk-test"})
	put := func(id, body string) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/service/"+id, strings.NewReader(body)).WithContext(rc))
		return w.Code
	}

	if code := put("sbx", `{"config":{"sandbox":{"domain":"fn.example","functions":{"enabled":false,"minInstances":0,"maxMinInstances":0}}}}`); code != 200 {
		t.Fatalf("save: %d", code)
	}
	if len(got) != 1 || got[0].id != "sbx" || got[0].was.MinInstances != 1 || got[0].was.MaxMinInstances != 1 ||
		got[0].next.MinInstances != 0 || got[0].next.MaxMinInstances != 0 || got[0].stored != 0 {
		t.Fatalf("handed over: %+v, want sbx from floor 1 / 1 to 0 / 0, after the save was stored", got)
	}
	if code := put("sbx", `{"config":{"sandbox":"not a block"`); code != 400 {
		t.Fatalf("a refused save: %d", code)
	}
	if code := put("pve", `{"name":"p2"}`); code != 200 {
		t.Fatalf("another provider kind: %d", code)
	}
	if len(got) != 1 {
		t.Fatalf("a refused save or another provider kind handed something over: %+v", got[1:])
	}
	if code := put("sbx", `{"config":{"sandbox":{"domain":"fn.example","functions":{"enabled":false,"public":{"enabled":true,"allowedProjects":["p1"]}}}}}`); code != 200 {
		t.Fatalf("a save with a public block: %d", code)
	}
	// A public block with no project list but "every project", or a rate limit out of bounds, is refused at the save,
	// on or off.
	for _, public := range []string{`{"enabled":true,"allowedProjects":["*"]}`, `{"enabled":true,"allowedProjects":["all"]}`, `{"enabled":true,"allowedProjects":["p1"],"rateLimit":{"rps":100001}}`,
		`{"enabled":true,"allowedProjects":["p1"],"rateLimit":{"rps":-1,"burst":5}}`, `{"enabled":false,"allowedProjects":["*"]}`, `{"enabled":false,"allowedProjects":["p1"],"rateLimit":{"burst":-1}}`} {
		if code := put("sbx", `{"config":{"sandbox":{"domain":"fn.example","functions":{"enabled":false,"public":`+public+`}}}}`); code != 400 {
			t.Errorf("public %s: %d, want 400", public, code)
		}
	}
	if want := []string{"sbx public=false", "sbx public=true"}; !slices.Equal(marked, want) {
		t.Fatalf("the marks were handed %v, want %v: after every stored save of the sandbox provider, and of no other", marked, want)
	}
}

// An operator's save of a provider keeps what a platform run wrote on it for its autoscaled groups, whatever the console
// read before: the page may be older than the run, and the run may write while the save is on its way.
func TestProviderSaveKeepsWhatARunWrote(t *testing.T) {
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("admin"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pgc) })
	dsn, _ := pgc.ConnectionString(ctx, "sslmode=disable")
	db, err := pgdoc.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(ctx) })
	if err := db.C(externalServiceCollection).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := &Handler{repo: NewRepo(db)}
	for _, doc := range []pgdoc.M{
		{"_id": "k8s", "name": "k", "config": map[string]any{"provider": "kamaji", "cluster": map[string]any{"controlPlaneRequests": true, "dnsZone": "a.example"}}},
		{"_id": "pve", "name": "p", "config": map[string]any{"provider": "proxmox", "sandbox": map[string]any{"pool": "sbx", "maxMachines": 6}}},
	} {
		if err := h.repo.InsertDocKeepID(ctx, externalServiceCollection, doc); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	r.Put("/service/{id}", h.externalServiceUpdate)
	put := func(id string, body io.Reader) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/service/"+id, body).WithContext(httpx.WithRC(ctx, &httpx.RequestContext{SigV4KeyID: "pk-test"})))
		doc, err := h.repo.FindDoc(ctx, externalServiceCollection, id)
		if w.Code != http.StatusOK || err != nil {
			t.Fatalf("save of %s: %d %s, %v", id, w.Code, w.Body, err)
		}
		return doc["config"].(map[string]any)
	}
	// The form of a page opened before the run turned the requests on.
	cluster := put("k8s", strings.NewReader(`{"name":"k2","config":{"cluster":{"dnsZone":"b.example","controlPlaneRequests":false}}}`))["cluster"].(map[string]any)
	if cluster["controlPlaneRequests"] != true || cluster["dnsZone"] != "b.example" {
		t.Errorf("the cluster block after a save: %v", cluster)
	}
	// A run holds memory after the save has read the provider: the body is read only then.
	esSvc, applied := externalservice.NewService(externalservice.NewRepo(db), nil), time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	run := func(mib int) {
		// A customer's network change, and what the state sync saw after it, come at any moment too.
		if err := esSvc.NotePVENetworkApply(ctx, "pve", applied); err != nil {
			t.Error(err)
		}
		if err := esSvc.SetPVETenantPath(ctx, "pve", externalservice.PVETenantPath{Nodes: []string{"pve1"}, At: applied}); err != nil {
			t.Error(err)
		}
		in := &platformlife.Installation{ID: "pi-1", ServiceID: "pve"}
		if err := h.PlatformSandboxSite(ctx, in, &platformlife.SandboxSite{ReservedMemory: map[string]int{"pve1": mib}}); err != nil {
			t.Error(err)
		}
	}
	cfg := put("pve", io.MultiReader(readerFunc(func([]byte) (int, error) { run(8192); return 0, io.EOF }), strings.NewReader(`{"name":"p2","config":{"sandbox":{"pool":"sbx"}}}`)))
	if held, _ := cfg["reservedPlatformMemory"].(map[string]any); held["pve1"] != float64(8192) || cfg["sandbox"].(map[string]any)["maxMachines"] != float64(6) {
		t.Errorf("the Proxmox provider after a save beside a run: %v", cfg)
	}
	if es := (&externalservice.ExternalService{Config: cfg}); !es.PVENetworkApplied().At.Equal(applied) || len(es.PVETenantPath().Nodes) != 1 {
		t.Errorf("the save took back what is known of the tenants' path: %v", cfg)
	}
	// So does the save of an installation, which writes the provider's network settings: the run writes while it asks Proxmox
	// for the zones.
	held := func() any {
		doc, err := h.repo.FindDoc(ctx, externalServiceCollection, "pve")
		if err != nil {
			t.Fatal(err)
		}
		return doc["config"].(map[string]any)["reservedPlatformMemory"]
	}
	if err := h.PlatformSandboxSite(ctx, &platformlife.Installation{ID: "pi-1", ServiceID: "pve"}, &platformlife.SandboxSite{ReservedMemory: map[string]int{}}); err != nil || held() != nil {
		t.Fatalf("nothing held: %v, %v", held(), err)
	}
	network := map[string]any{"defaultZone": "lan", "zones": map[string]any{"lan": map[string]any{"kind": "simple"}}}
	if _, err := h.repo.SetFields(ctx, externalServiceCollection, "pve", pgdoc.M{"config.network": network}); err != nil {
		t.Fatal(err)
	}
	h.pveFor = func(*externalservice.ExternalService) (*pve.Service, error) { run(8192); return nil, io.EOF }
	in := &platformlife.Installation{ID: "pi-1", ServiceID: "pve"}
	in.Spec.Seed.Address = "192.0.2.5"
	ch := h.platformSiteDefaults(ctx, in, &externalservice.ExternalService{ID: "pve", Config: map[string]any{"network": network}})
	if ch == nil || len(ch.BlockedCIDRs) != 1 || held() == nil {
		t.Errorf("an installation saved beside a run: %+v, held %v", ch, held())
	}

	// And the run's write keeps what a save wrote that it waited for.
	done := make(chan struct{})
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := h.repo.SetFields(ctx, externalServiceCollection, "pve", pgdoc.M{"name": "p3"}); err != nil {
			return err
		}
		go func() { defer close(done); run(16384) }()
		time.Sleep(500 * time.Millisecond) // it has read the row by now, or waits for it
		return nil
	})
	<-done
	if doc, ferr := h.repo.FindDoc(ctx, externalServiceCollection, "pve"); err != nil || ferr != nil || doc["name"] != "p3" {
		t.Errorf("the provider after a run that wrote beside a save: %v, %v, %v", doc["name"], err, ferr)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
