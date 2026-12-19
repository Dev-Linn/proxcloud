//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// TestPlatformFunctionsAtTheSave drives the saves and the run start of an installation whose functions a run built,
// against PostgreSQL:
//   - functions off is refused with 409 functions_block_on while the sandbox provider's functions block is on (a
//     function created while the run takes the objects away would be stranded), then with functions_exist while the
//     provider holds a function, and stores nothing;
//   - functions on is refused while the portal's certificate at portalURL does not verify with portalCA (spike
//     S0-a): a certificate that names no portal host, as Traefik's default in compose TLS mode internal;
//   - rotateFunctionWakeToken is taken by an apply of such an installation and recorded on the run, and refused on a
//     remove and where no run built functions.
func TestPlatformFunctionsAtTheSave(t *testing.T) {
	ctx := context.Background()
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
	call := func(method, path, body string) (int, string, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var a struct {
			Errors struct {
				Details map[string]any `json:"details"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		code, _ := a.Errors.Details["code"].(string)
		return w.Code, code, w.Body.String()
	}
	base := "/admin/platform/installations"
	status, _, raw := call(http.MethodPost, base, platformBody("10.200.200.1", 2, 0))
	var created struct {
		Data platformlife.Installation `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &created); err != nil || status != http.StatusOK || created.Data.ID == "" {
		t.Fatalf("create: %d %s", status, raw)
	}
	id := created.Data.ID
	jobs := durablejobs.New(db)
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var run *platformlife.Run
	if _, err := store.StartRun(ctx, jobs, id, platformlife.RunApply, "admin-sub", "", "", "", platformlife.SeedBackup{}, platformlife.RollRead{}, true, false); !errors.Is(err, platformlife.ErrNoFunctionWake) {
		t.Fatalf("a rotation where no run built functions: %v", err)
	}
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	// A run built shared sandboxes with functions and registered the sandbox provider, whose functions block is on.
	sandbox := pgdoc.M{"placement": "shared", "nodeRange": "10.200.200.64/28", "proxyAddress": "10.200.200.210", "count": 1, "domain": "sbx.example.org",
		"functions": pgdoc.M{"enabled": true, "portalURL": "https://portal.example.org"}}
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"spec.sandbox": sandbox, "status": pgdoc.M{"phase": "ready",
		"bom":       pgdoc.M{"release": cur.Release, "sha256": cur.SHA256},
		"sandbox":   pgdoc.M{"placement": "shared", "nodeRange": "10.200.200.64/28", "proxyAddress": "10.200.200.210", "count": 1, "functions": pgdoc.M{"portalURL": "https://portal.example.org", "tokenVersion": "pr-1"}},
		"providers": pgdoc.M{"sandbox": "svc-sbx"}}}, nil); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-sbx", "name": "lab Sandboxes", "type": "CLOUD", "status": "DISABLED",
		"config": pgdoc.M{"provider": "sandbox", "region": "lab", platformlife.ProviderMarker: id, "sandbox": pgdoc.M{"proxmoxServiceId": "svc-pve", "mode": "shared",
			"functions": pgdoc.M{"enabled": true}}}})
	withSandbox := func(fn map[string]any) string {
		sb, _ := json.Marshal(map[string]any{"placement": "shared", "nodeRange": "10.200.200.64/28", "proxyAddress": "10.200.200.210", "count": 1,
			"nodes": []string{"pve1"}, "domain": "sbx.example.org", "functions": fn})
		return strings.Replace(platformBody("10.200.200.1", 2, 1), `"spec":{`, `"spec":{"sandbox":`+string(sb)+`,`, 1)
	}
	off := withSandbox(map[string]any{"enabled": false})
	status, code, raw := call(http.MethodPut, base+"/"+id, off)
	if status != http.StatusConflict || code != "functions_block_on" || !strings.Contains(raw, "Switch the block off on the sandbox provider") {
		t.Fatalf("off with the provider's block on: %d %s %s", status, code, raw)
	}
	if got, err := store.Get(ctx, id); err != nil || got.Rev != 1 || !got.Spec.Sandbox.Functions.Enabled {
		t.Fatalf("the refused save stored something: %+v %v", got, err)
	}
	if _, err := db.C("externalService").SetByID(ctx, "svc-sbx", pgdoc.M{"config.sandbox.functions": pgdoc.M{"enabled": false}}, nil); err != nil {
		t.Fatal(err)
	}
	h.SetPlatformFunctions(func(context.Context, string) (bool, error) { return true, nil }, nil)
	if status, code, raw = call(http.MethodPut, base+"/"+id, off); status != http.StatusConflict || code != "functions_exist" {
		t.Fatalf("off with a function: %d %s %s", status, code, raw)
	}

	// On, with a portal whose certificate names none of its hosts: refused at the save, and the refusal names the way out.
	portal := httptest.NewUnstartedServer(http.NotFoundHandler())
	portal.StartTLS() // httptest's own certificate: an authority no root and no portalCA here holds
	t.Cleanup(portal.Close)
	status, _, raw = call(http.MethodPut, base+"/"+id, withSandbox(map[string]any{"enabled": true, "portalURL": portal.URL}))
	if status != http.StatusBadRequest || !strings.Contains(raw, "cannot verify the portal's certificate") || !strings.Contains(raw, "acme-http") {
		t.Fatalf("on with a portal that cannot be verified: %d %s", status, raw)
	}

	// The rotation: taken by an apply and recorded on the run; refused on a remove.
	if _, err := store.StartRun(ctx, jobs, id, platformlife.RunRemove, "admin-sub", "", "", "", platformlife.SeedBackup{}, platformlife.RollRead{}, true, false); !errors.Is(err, platformlife.ErrNoFunctionWake) {
		t.Fatalf("a rotation on a remove: %v", err)
	}
	// Nor on the seed part of an upgrade: it ends before the token is made, and would record a rotation that never happens.
	if _, err := store.StartRun(ctx, jobs, id, platformlife.RunApply, "admin-sub", "", "", platformlife.PartSeed, platformlife.SeedBackup{}, platformlife.RollRead{}, true, false); !errors.Is(err, platformlife.ErrNoFunctionWake) {
		t.Fatalf("a rotation on part seed: %v", err)
	}
	run, err = store.StartRun(ctx, jobs, id, platformlife.RunApply, "admin-sub", "", "", "", platformlife.SeedBackup{}, platformlife.RollRead{}, true, false)
	if err != nil || !run.RotateFunctionWake {
		t.Fatalf("a rotation of built functions: %+v %v", run, err)
	}
	if stored, err := store.Run(ctx, run.ID); err != nil || stored == nil || !stored.RotateFunctionWake {
		t.Fatalf("the stored run: %+v %v", stored, err)
	}
}
