//go:build integration

package integration

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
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

// TestPlatformDatabaseEngines: spec.databases at the save. An unknown engine is refused; an installed platform whose
// BOM has no operator is refused with the upgrade that brings it; a PUT without the block keeps the engines; and an
// engine whose operator a run took on cannot be dropped.
func TestPlatformDatabaseEngines(t *testing.T) {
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
	body := func(rev int64, block string) string {
		return strings.Replace(platformBody("10.200.200.1", 2, rev), `"spec":{`, `"spec":{`+block, 1)
	}
	call := func(method, path, input string, status int, want string) platformlife.Installation {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: "admin-sub"})))
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s: %d %s, want %d %q", method, path, w.Code, w.Body, status, want)
		}
		var a struct {
			Data platformlife.Installation `json:"data"`
		}
		if status == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
		}
		return a.Data
	}
	engines := func(in platformlife.Installation) []string {
		if in.Spec.Databases == nil {
			return nil
		}
		return in.Spec.Databases.Engines
	}
	const mariadb = `"databases":{"engines":["mariadb"]},`
	call(http.MethodPost, base, body(0, `"databases":{"engines":["oracle"]},`), http.StatusBadRequest, `is not one of mariadb`)
	in := call(http.MethodPost, base, body(0, ""), http.StatusOK, "")
	if in.Spec.Databases != nil {
		t.Fatalf("a spec without the block: %+v", in.Spec.Databases)
	}
	one := base + "/" + in.ID
	status := func(release, sha string, engines ...string) {
		t.Helper()
		if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, in.ID, pgdoc.M{"status": pgdoc.M{"phase": "ready",
			"bom": pgdoc.M{"release": release, "sha256": sha}, "databaseEngines": engines}}, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	prev, err := platformlife.Previous()
	if err != nil {
		t.Fatal(err)
	}
	old := prev[slices.IndexFunc(prev, func(b platformlife.Embedded) bool { return b.Release == "0.15.3" })]
	status(old.Release, old.SHA256)
	call(http.MethodPut, one, body(1, mariadb), http.StatusBadRequest, "(release 0.15.3) has no operator for mariadb. Upgrade the platform to release")

	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	status(cur.Release, cur.SHA256)
	if got := engines(call(http.MethodPut, one, body(1, mariadb), http.StatusOK, "")); !slices.Equal(got, []string{"mariadb"}) {
		t.Fatalf("saved: %v", got)
	}
	if got := engines(call(http.MethodPut, one, body(2, ""), http.StatusOK, "")); !slices.Equal(got, []string{"mariadb"}) {
		t.Fatalf("a PUT without the block: %v", got)
	}
	status(cur.Release, cur.SHA256, "mariadb")
	call(http.MethodPut, one, body(3, `"databases":{},`), http.StatusConflict, "spec.databases.engines (mariadb")
	// Before a run took the engine on, an empty block takes it out.
	status(cur.Release, cur.SHA256)
	if got := engines(call(http.MethodPut, one, body(3, `"databases":{},`), http.StatusOK, "")); len(got) != 0 {
		t.Fatalf("an empty block: %v", got)
	}
}
