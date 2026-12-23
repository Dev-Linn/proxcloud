//go:build integration

package integration

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// TestPlatformAutoscaleSettings: a group's autoscale object at the save of an installed platform. It is refused while the
// platform's BOM has no autoscaler, kept by a PUT that leaves it out, and off only when that is said; the plan then has
// its row, and blocks it while the clusters do not answer.
func TestPlatformAutoscaleSettings(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": "https://127.0.0.1:1", "tokenId": "proxcloud@pve!platform", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}, "secret": pgdoc.M{"tokenSecret": enc.Encrypt(portalToken)}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	store := platformlife.NewStore(db, enc)
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()),
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h.SetPlatform(store)
	router := chi.NewRouter()
	h.Routes(router)
	const base = "/admin/platform/installations"
	body := func(rev int64, autoscale string) string {
		return strings.Replace(platformBody("10.200.200.1", 2, rev), `"name":"dbaas"`, `"name":"dbaas"`+autoscale, 1)
	}
	call := func(method, path, input string, status int, want string, into any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: "admin-sub"})))
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s: %d %s, want %d %q", method, path, w.Code, w.Body, status, want)
		}
		if into != nil {
			if err := json.Unmarshal(w.Body.Bytes(), &struct {
				Data any `json:"data"`
			}{into}); err != nil {
				t.Fatal(err)
			}
		}
	}
	const on, off = `,"autoscale":{"enabled":true,"min":1,"max":4}`, `,"autoscale":{"enabled":false}`
	var in platformlife.Installation
	call(http.MethodPost, base, body(0, ""), http.StatusOK, "", &in)
	one := base + "/" + in.ID
	status := func(release, sha string) {
		t.Helper()
		if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, in.ID, pgdoc.M{"status": pgdoc.M{"phase": "ready",
			"bom": pgdoc.M{"release": release, "sha256": sha}, "clusters": []pgdoc.M{{"name": "pc-platform"}}}}, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	put := func(rev int64, autoscale string) *platformlife.Autoscale {
		t.Helper()
		var got platformlife.Installation
		call(http.MethodPut, one, body(rev, autoscale), http.StatusOK, "", &got)
		return got.Spec.Clusters[0].NodeGroups[2].Autoscale
	}
	prev, err := platformlife.Previous()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range prev {
		if b.Release == "0.16.0" {
			status(b.Release, b.SHA256)
		}
	}
	call(http.MethodPut, one, body(1, on), http.StatusBadRequest, "which has no node autoscaler", nil)
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	status(cur.Release, cur.SHA256)
	call(http.MethodPut, one, body(1, `,"autoscale":{"enabled":true,"min":3,"max":2}`), http.StatusBadRequest, "autoscale.max 2", nil)
	if got := put(1, on); got == nil || *got != (platformlife.Autoscale{Enabled: true, Min: 1, Max: 4}) {
		t.Fatalf("saved: %+v", got)
	}
	if got := put(2, ""); got == nil || !got.Enabled || got.Max != 4 {
		t.Fatalf("a PUT without the object: %+v", got)
	}
	var plan platformlife.Plan
	call(http.MethodGet, one+"/plan", "", http.StatusOK, "autoscale/dbaas", &plan)
	if len(plan.Blocking) != 1 || !strings.HasPrefix(plan.Blocking[0], "autoscale/dbaas: ") || !strings.HasSuffix(plan.Blocking[0], "read the plan again") {
		t.Fatalf("the plan of a platform whose clusters do not answer: %q", plan.Blocking)
	}
	if got := put(3, off); got == nil || got.Enabled {
		t.Fatalf("off: %+v", got)
	}
	call(http.MethodGet, one+"/plan", "", http.StatusOK, "", &plan)
	for _, c := range plan.Changes {
		if c.Name == "autoscale/dbaas" {
			t.Fatalf("a group no run ever autoscaled has a row after off: %+v", c)
		}
	}
	// The memory a run holds for the groups' maximum: written on the provider's row, and what every placement reads there.
	if err := h.PlatformSandboxSite(ctx, &in, &platformlife.SandboxSite{ReservedMemory: map[string]int{"pve1": 24576}}); err != nil {
		t.Fatal(err)
	}
	es, err := externalservice.NewService(externalservice.NewRepo(db), enc).Get(ctx, "svc-pve")
	if err != nil || len(es.PVEConfig().ReservedPlatformMemory) != 1 || es.PVEConfig().ReservedPlatformMemory["pve1"] != 24576 {
		t.Fatalf("the reserved memory of the provider: %v, %v", es.PVEConfig().ReservedPlatformMemory, err)
	}
}
