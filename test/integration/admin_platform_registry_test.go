//go:build integration

package integration

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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

// spec.registry over the routes: refused while the release has no registry; the token of its own beside the gateway's;
// only a publicly trusted certificate; a PUT without the block keeps it and none switches it off once a run began; the
// Remove refused without the approval, with the functions' names; and the provider's keys sealed, rewritten and read back.
func TestPlatformRegistry(t *testing.T) {
	ctx, db, enc := t.Context(), freshPG(t), textcrypt.New("test-key-0123456789abcdef0123456789")
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": "https://127.0.0.1:1", "tokenId": "proxcloud@pve!platform", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}, "secret": pgdoc.M{"tokenSecret": enc.Encrypt(portalToken)}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	store, jobs := platformlife.NewStore(db, enc), durablejobs.New(db)
	keys, err := textcrypt.NewBlobKeys("k1", map[string]string{"k1": "0123456789abcdef0123456789abcdef-platform-test"})
	if err != nil {
		t.Fatal(err)
	}
	store.Keys = keys
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	services := externalservice.NewService(externalservice.NewRepo(db), enc)
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()), services, "", "", "")
	h.SetPlatform(store)
	h.SetPlatformRuns(jobs)
	h.SetAPIBaseURL("https://portal.example.org")
	asked := ""
	h.SetRegistryFunctions(func(_ context.Context, host string) ([]string, error) {
		asked = host
		return []string{"resize (project p1)"}, nil
	})
	router := chi.NewRouter()
	h.Routes(router)
	call := func(method, path, body string, want int, says ...string) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: "admin-sub"})))
		for _, s := range says {
			if !strings.Contains(w.Body.String(), s) {
				t.Fatalf("%s %s: %d without %q: %s", method, path, w.Code, s, w.Body)
			}
		}
		if w.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	var created struct {
		Data platformlife.Installation `json:"data"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodPost, "/admin/platform/installations", platformBody("10.200.200.1", 2, 0), http.StatusOK)), &created); err != nil {
		t.Fatal(err)
	}
	path := "/admin/platform/installations/" + created.Data.ID
	save := func(block string) string {
		t.Helper()
		in, err := store.Get(ctx, created.Data.ID)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Replace(platformBody("10.200.200.1", 2, in.Rev), `"spec":{`, `"spec":{`+block, 1)
	}
	const block = `"registry":{"enabled":true,"host":"registry.example.org","address":"10.200.200.206","sizeGiB":100,"tls":{"mode":"acme-dns-cloudflare","acmeEmail":"ops@example.org"}},`

	// This release's BOM has no registry yet.
	call(http.MethodPut, path, save(block), http.StatusBadRequest, "has no container registry", "no Cloudflare API token is stored for the zone of registry.example.org")
	saved := platformlife.Current
	defer func() { platformlife.Current = saved }()
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	bom := *cur.BOM
	bom.Components = append(slices.Clone(bom.Components), platformlife.Component{Name: "registry", Cluster: "workload", Wave: 4, Install: "application", Namespace: "registry", Group: "system", Stateful: true,
		Feature: "registry", Chart: platformlife.Chart{Repo: "ghcr.io/mutex-solutions/charts", Name: "proxcloud-registry", Version: "0.1.0", Digest: "sha256:" + strings.Repeat("e", 64)}})
	if err := bom.Validate(); err != nil {
		t.Fatal(err)
	}
	platformlife.Current = func() (platformlife.Embedded, error) {
		return platformlife.Embedded{SHA256: cur.SHA256, BOM: &bom}, nil
	}

	// Without any Cloudflare token: the block is saved switched off, the certificate checked against its host, and then the
	// registry turned on with it. Nothing asks for the other first.
	upload := func(names ...string) string {
		now := time.Now()
		_, _, ca, caKey := testCert(t, nil, nil, []string{"test issuer"}, now.Add(-48*time.Hour), now.AddDate(5, 0, 0), true)
		chain, key, _, _ := testCert(t, ca, caKey, names, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
		b, _ := json.Marshal(map[string]string{"certificate": chain, "privateKey": key})
		return string(b)
	}
	own := strings.Replace(block, `"tls":{"mode":"acme-dns-cloudflare","acmeEmail":"ops@example.org"}`, `"tls":{"mode":"upload"}`, 1)
	draft := strings.Replace(own, `"enabled":true`, `"enabled":false`, 1)
	call(http.MethodPut, path+"/certificates/registry", upload("registry.example.org"), http.StatusConflict, "no_registry_host", "With enabled false")
	call(http.MethodPut, path, save(own), http.StatusBadRequest, "no certificate of yours is stored for the registry", "save it with enabled false")
	call(http.MethodPut, path, save(draft), http.StatusOK)
	call(http.MethodPut, path+"/certificates/registry", upload("other.example.org"), http.StatusBadRequest, "does not name registry.example.org")
	call(http.MethodPut, path+"/certificates/registry", upload("registry.example.org"), http.StatusBadRequest, "is not publicly trusted")
	// No public authority signs for a test: its certificate is stored as an upload stores it.
	storeCert := func(name string) {
		t.Helper()
		if err := db.C(platformlife.SecretCollection).Upsert(ctx, created.Data.ID, pgdoc.M{"_id": created.Data.ID, "certificates": pgdoc.M{"registry": pgdoc.M{"fingerprint": "0123456789abcdef", "dnsNames": []string{name},
			"notBefore": time.Now().Add(-time.Hour), "notAfter": time.Now().AddDate(0, 6, 0), "sealed": "x"}}}); err != nil {
			t.Fatal(err)
		}
	}
	storeCert("images.example.org")
	call(http.MethodPut, path, save(own), http.StatusBadRequest, "does not name registry.example.org") // the host changed after the upload
	storeCert("registry.example.org")
	call(http.MethodPut, path, save(own), http.StatusOK, `"enabled":true`)
	call(http.MethodPut, path, save(`"registry":{"enabled":false},`), http.StatusOK)

	// Its own token goes beside the gateway's and never into an answer.
	const token, ownToken = "cf-gateway-0123456789abcdef", "cf-registry-0123456789abcdef"
	call(http.MethodPut, path+"/store-acme-token", `{"provider":"cloudflare","token":"`+token+`","use":"sandbox"}`, http.StatusNotFound, "for use s3-gateway or registry only")
	if raw := call(http.MethodPut, path+"/store-acme-token", `{"provider":"cloudflare","token":"`+token+`"}`, http.StatusOK, `"storeAcme":{"provider":"cloudflare","stored":true}`); strings.Contains(raw, "registryAcme") {
		t.Errorf("the gateway's token is shown as the registry's: %s", raw)
	}
	if raw := call(http.MethodPut, path+"/store-acme-token", `{"provider":"cloudflare","token":"`+ownToken+`","use":"registry"}`, http.StatusOK, `"registryAcme":{"provider":"cloudflare","stored":true}`); strings.Contains(raw, ownToken) {
		t.Error("the answer holds the token")
	}
	sec, err := store.Secrets(ctx, created.Data.ID)
	if err != nil || sec.StoreACME.CloudflareToken != token || sec.Registry.CloudflareToken != ownToken {
		t.Fatalf("the two tokens: %v", err)
	}
	var doc map[string]any
	if _, err := db.C(platformlife.SecretCollection).Get(ctx, created.Data.ID, &doc); err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(doc); strings.Contains(string(raw), ownToken) || strings.Contains(string(raw), token) {
		t.Error("a token is stored in clear")
	}

	// Another installation's registry has the host, also one a Remove left disabled.
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-theirs", "name": "Their Registry", "type": "CLOUD", "status": "DISABLED", "config": pgdoc.M{"provider": "registry",
		platformlife.ProviderMarker: "pi-theirs", "registry": pgdoc.M{"host": "registry.example.org"}}})
	call(http.MethodPut, path, save(block), http.StatusBadRequest, "spec.registry.host: the provider", "Their Registry", "has the registry host registry.example.org already")
	if _, err := db.C("externalService").DeleteByID(ctx, "svc-theirs"); err != nil {
		t.Fatal(err)
	}
	// The save takes the block and fills in the portal's own address.
	call(http.MethodPut, path, save(block), http.StatusOK, `"portalURL":"https://portal.example.org"`)
	call(http.MethodPut, path+"/certificates/images", upload("registry.example.org"), http.StatusNotFound, "s3-gateway or registry only")

	// A run began to build it on an installed platform.
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, created.Data.ID, pgdoc.M{"status": pgdoc.M{"phase": "ready", "bom": pgdoc.M{"release": cur.Release, "sha256": cur.SHA256},
		"providers": pgdoc.M{"registry": "svc-r"}, "registry": pgdoc.M{"host": "registry.example.org", "address": "10.200.200.206", "sizeGiB": 100, "defaultQuotaGiB": 10}}}, nil); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPut, path, save(""), http.StatusOK, `"host":"registry.example.org"`)
	call(http.MethodPut, path, save(`"registry":{"enabled":false},`), http.StatusConflict, "fixed_fields", "does not switch one off")
	call(http.MethodPut, path, save(strings.Replace(block, "registry.example.org", "images.example.org", 1)), http.StatusConflict, "fixed_fields", "spec.registry.host")
	call(http.MethodPost, path+"/runs", `{"kind":"remove"}`, http.StatusConflict, `"registry_preserved"`, "These functions run its images: resize (project p1)")
	if asked != "registry.example.org" {
		t.Errorf("functions of %q", asked)
	}
	call(http.MethodPost, path+"/runs", `{"kind":"remove","deleteData":"delete the data"}`, http.StatusAccepted)

	// The provider: made once, its keys sealed; the next run writes them again, as after a Remove.
	newKeys := func() *platformlife.RegistrySecrets {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		return &platformlife.RegistrySecrets{SigningKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), PullKey: base64.StdEncoding.EncodeToString(der[:32])}
	}
	in := platformlife.RenderInput{ID: created.Data.ID, Name: "lab", Region: "lab", Registry: &platformlife.RenderRegistry{RegistryStatus: platformlife.RegistryStatus{Host: "registry.example.org", QuotaGiB: 20}}}
	first := ""
	for i, functions := range []bool{false, true} {
		k := newKeys()
		id, err := h.PlatformRegister(ctx, platformlife.RegistryProviderBody(in, k, functions))
		if err != nil || i > 0 && id != first {
			t.Fatalf("registration %d: %q %v", i, id, err)
		}
		first = id
		es, err := services.RegistryByHost(ctx, "registry.example.org")
		if err != nil || es == nil || es.ID != id {
			t.Fatalf("the token service finds %v: %v", es, err)
		}
		cfg, err := es.RegistryConfig()
		if err != nil || cfg.Functions != functions || cfg.QuotaBytes != 20<<30 || base64.StdEncoding.EncodeToString(cfg.PullKey) != k.PullKey {
			t.Fatalf("registration %d reads back as %+v: %v", i, cfg, err)
		}
		if der, _ := x509.MarshalPKCS8PrivateKey(cfg.SigningKey); !strings.Contains(k.SigningKey, base64.StdEncoding.EncodeToString(der)[:40]) {
			t.Fatalf("registration %d kept another signing key", i)
		}
		if _, err := db.C("externalService").Get(ctx, id, &doc); err != nil {
			t.Fatal(err)
		}
		if raw, _ := json.Marshal(doc); strings.Contains(string(raw), k.PullKey) || strings.Contains(string(raw), "PRIVATE KEY") {
			t.Error("a key is stored in clear")
		}
	}

	// One registry a host: of two installations that register it at once one is refused, by its name on the first try and
	// again on each later one, and logins go on to the other.
	body := func(id, host string) map[string]any {
		return platformlife.RegistryProviderBody(platformlife.RenderInput{ID: id, Name: "site " + id, Region: "lab", Registry: &platformlife.RenderRegistry{RegistryStatus: platformlife.RegistryStatus{Host: host, QuotaGiB: 20}}}, newKeys(), false)
	}
	for i := range 20 {
		host, start, errs := fmt.Sprintf("r%d.example.org", i), make(chan struct{}), make(chan error, 2)
		for _, id := range []string{"pi-a", "pi-b"} {
			b := body(fmt.Sprint(id, i), host)
			go func() {
				<-start
				_, err := h.PlatformRegister(ctx, b)
				errs <- err
			}()
		}
		close(start)
		one, two := <-errs, <-errs
		if one == nil {
			one, two = two, one
		}
		if two != nil || !errors.Is(one, platformlife.ErrProviderConflict) || !strings.Contains(one.Error(), "has the registry host "+host+" already") {
			t.Fatalf("two at once: %v, %v", one, two)
		}
		if es, err := services.RegistryByHost(ctx, host); err != nil || es == nil {
			t.Fatalf("logins at %s: %v", host, err)
		}
	}
	// The row a Remove leaves still has the host, for the token service too: its own next install takes it again, another
	// installation only once the row is gone, and hears so when it is saved.
	if err := h.PlatformDisable(ctx, created.Data.ID); err != nil {
		t.Fatal(err)
	}
	other := body("pi-other", "registry.example.org")
	if _, err := h.PlatformRegister(ctx, other); !errors.Is(err, platformlife.ErrProviderConflict) || !strings.Contains(err.Error(), "(DISABLED)") {
		t.Errorf("a host a removed registry still has: %v", err)
	}
	if id, err := h.PlatformRegister(ctx, body(created.Data.ID, "registry.example.org")); err != nil || id != first {
		t.Errorf("its own next install: %q %v", id, err)
	}
	if _, err := db.C("externalService").DeleteByID(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PlatformRegister(ctx, other); err != nil {
		t.Errorf("the row is gone: %v", err)
	}
}

// A run's write takes the secrets record away once it holds none. A Cloudflare token stored for the registry before
// anything else is one.
func TestRegistryTokenAloneSurvivesARun(t *testing.T) {
	ctx, db := t.Context(), freshPG(t)
	store := platformlife.NewStore(db, textcrypt.New("test-key-0123456789abcdef0123456789"))
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, db, platformlife.InstallationCollection, pgdoc.M{"_id": "pi-1", "name": "lab", "serviceId": "svc-pve"})
	if err := store.SaveRun(ctx, &platformlife.Run{ID: "pr-1", InstallationID: "pi-1", Kind: platformlife.RunApply, State: platformlife.RunRunning}); err != nil {
		t.Fatal(err)
	}
	const token = "cf-registry-0123456789abcdef"
	if _, err := store.SaveStoreACMEToken(ctx, "pi-1", platformlife.CertRegistry, token); err != nil {
		t.Fatal(err)
	}
	if err := store.Mutate(ctx, "pr-1", func(*platformlife.Run, *platformlife.Installation, *platformlife.Secrets) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if sec, err := store.Secrets(ctx, "pi-1"); err != nil || sec == nil || sec.Registry == nil || sec.Registry.CloudflareToken != token {
		t.Errorf("after the first write of a run: %+v %v", sec, err)
	}
}
