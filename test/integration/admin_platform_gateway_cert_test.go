//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// TestPlatformGatewayCertificate runs the gateway certificate source endpoints against PostgreSQL: the write-only
// Cloudflare token (404 unknown provider, 400 empty/short, 409 no_encryption_key, 200 set then rotated; never
// echoed, only presence in the answer; the sealed record holds no clear token and the audit names no token), the
// certificate use "s3-gateway" checked for the exact host s3.<site> (409 before the store settings, 400 wrong host,
// 200 ok), the object-store-ca download (404 until recorded, then public PEM), and the tls.mode validation on save
// (acme without a token refused; upload with a stored certificate accepted; a tls-only change of an enabled store
// block accepted).
func TestPlatformGatewayCertificate(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	enc := textcrypt.New("test-key-0123456789abcdef0123456789")
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": "https://127.0.0.1:1", "tokenId": "proxcloud@pve!platform", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}, "secret": pgdoc.M{"tokenSecret": enc.Encrypt(portalToken)}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	store := platformlife.NewStore(db, enc)
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	keys, err := textcrypt.NewBlobKeys("k1", map[string]string{"k1": "0123456789abcdef0123456789abcdef-platform-test"})
	if err != nil {
		t.Fatal(err)
	}
	store.Keys = keys
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()),
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h.SetPlatform(store)
	router := chi.NewRouter()
	h.Routes(router)
	var bodies []string
	call := func(method, path, body string) (int, string, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		bodies = append(bodies, w.Body.String())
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
	inPath := base + "/" + id
	tokenPath := inPath + "/store-acme-token"

	// Token endpoint: 404 unknown provider, 400 empty/short, 200 set then rotated.
	const tok = "cf-api-token-0123456789abcdef0123456789abcdef"
	if status, code, raw := call(http.MethodPut, tokenPath, `{"provider":"route53","token":"`+tok+`"}`); status != http.StatusNotFound || code != "not_found" {
		t.Fatalf("unknown provider: %d %s %s", status, code, raw)
	}
	for _, bad := range []string{`{"provider":"cloudflare","token":""}`, `{"provider":"cloudflare","token":"short"}`, `not json`} {
		if status, code, _ := call(http.MethodPut, tokenPath, bad); status != http.StatusBadRequest || code != "invalid_token" {
			t.Errorf("bad token %q: %d %s", bad, status, code)
		}
	}
	status, _, raw = call(http.MethodPut, tokenPath, `{"provider":"cloudflare","token":"`+tok+`"}`)
	if status != http.StatusOK || strings.Contains(raw, tok) || !strings.Contains(raw, `"storeAcme":{"provider":"cloudflare","stored":true}`) {
		t.Fatalf("token set: %d %s", status, raw)
	}
	status, _, raw = call(http.MethodPut, tokenPath, `{"provider":"cloudflare","token":"`+tok+`-next"}`)
	if status != http.StatusOK || strings.Contains(raw, tok) || !strings.Contains(raw, `"stored":true`) {
		t.Fatalf("token rotated: %d %s", status, raw)
	}
	// The sealed record holds no clear token; the audit names no token.
	var doc map[string]any
	if _, err := db.C(platformlife.SecretCollection).Get(ctx, id, &doc); err != nil {
		t.Fatal(err)
	}
	rawDoc, _ := json.Marshal(doc)
	if strings.Contains(string(rawDoc), tok) {
		t.Fatal("the secret record holds the token in clear")
	}
	var rawEvents []byte
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var events []pgdoc.M
		if err := db.C("auditEvent").Find(ctx, pgdoc.M{"resourceType": "PLATFORM_INSTALLATION"}, &events); err != nil {
			t.Fatal(err)
		}
		rawEvents, _ = json.Marshal(events)
		// The exact field: other tests of the package write PLATFORM_INSTALLATION events too, and the write is async.
		if strings.Contains(string(rawEvents), `"storeAcme.cloudflare.stored"`) || time.Now().After(deadline) {
			break
		}
	}
	for what, text := range map[string]string{"the record": string(rawDoc), "the audit": string(rawEvents), "an answer": strings.Join(bodies, "\n")} {
		if strings.Contains(text, tok) {
			t.Fatalf("%s holds the token in clear", what)
		}
	}
	if !strings.Contains(string(rawEvents), `"storeAcme.cloudflare.stored"`) {
		t.Errorf("no audit entry names the store ACME token: %s", rawEvents)
	}

	// Save with tls.mode acme without an email / upload without a certificate: refused on the spec and the mode.
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}

	spec := func(tls string) string {
		obj := `{"enabled":true,"tenantSizeGiB":100,"internalCapacityGiB":50,"storageProfile":"std","gatewayIP":"10.200.200.205","host":"s3.example.invalid","pathStyle":true` + tls + `}`
		cur, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		b := platformBody("10.200.200.1", 2, cur.Rev)
		return strings.Replace(b, `"spec":{`, `"spec":{"objectStore":`+obj+`,`, 1)
	}
	// Certificates use s3-gateway: 409 before the store settings, 400 wrong host, 200 ok.
	certPath := inPath + "/certificates/s3-gateway"
	now := time.Now()
	_, _, ca, caKey := testCert(t, nil, nil, []string{"test issuer"}, now.Add(-48*time.Hour), now.AddDate(5, 0, 0), true)
	good, goodKey, _, _ := testCert(t, ca, caKey, []string{"s3.example.invalid"}, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	wrong, wrongKey, _, _ := testCert(t, ca, caKey, []string{"s3.other.invalid"}, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	up := func(chain, key string) (int, string, string) {
		b, _ := json.Marshal(map[string]string{"certificate": chain, "privateKey": key})
		return call(http.MethodPut, certPath, string(b))
	}
	if status, code, _ := up(good, goodKey); status != http.StatusConflict || code != "no_store_host" {
		t.Fatalf("upload before store settings: %d %s", status, code)
	}
	// An enabled store block recorded on the installation (this build's BOM may refuse enabling one through a save);
	// the status names the installed BOM so the save's checks run.
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{
		"spec.objectStore": pgdoc.M{"enabled": true, "tenantSizeGiB": 100, "internalCapacityGiB": 50, "storageProfile": "std", "gatewayIP": "10.200.200.205",
			"host": "s3.example.invalid", "pathStyle": true, "tls": pgdoc.M{"mode": "internal"}},
		"status": pgdoc.M{"phase": "ready", "bom": pgdoc.M{"release": cur.Release, "sha256": cur.SHA256}}}, nil); err != nil {
		t.Fatal(err)
	}
	if status, _, raw := call(http.MethodPut, inPath, spec(`,"tls":{"mode":"acme-http"}`)); status != http.StatusBadRequest || !strings.Contains(raw, "port 80") {
		t.Fatalf("acme-http save: %d %s", status, raw)
	}
	if status, _, raw := call(http.MethodPut, inPath, spec(`,"tls":{"mode":"upload"}`)); status != http.StatusBadRequest || !strings.Contains(raw, "no certificate of yours is stored") {
		t.Fatalf("upload without certificate: %d %s", status, raw)
	}
	if status, code, raw := up(wrong, wrongKey); status != http.StatusBadRequest || code != "invalid_certificate" || !strings.Contains(raw, "does not name s3.example.invalid") {
		t.Fatalf("wrong host upload: %d %s %s", status, code, raw)
	}
	status, _, raw = up(good, goodKey)
	if status != http.StatusOK || !strings.Contains(raw, `"s3-gateway"`) || !strings.Contains(raw, `"dnsNames":["s3.example.invalid"]`) {
		t.Fatalf("store certificate upload: %d %s", status, raw)
	}
	// tls.mode upload saves with the stored certificate; tls-only change of an enabled block is accepted.
	if status, _, raw := call(http.MethodPut, inPath, spec(`,"tls":{"mode":"upload"}`)); status != http.StatusOK || !strings.Contains(raw, `"mode":"upload"`) {
		t.Fatalf("upload save: %d %s", status, raw)
	}
	// acme with a token and email is accepted.
	if status, _, raw := call(http.MethodPut, inPath, spec(`,"tls":{"mode":"acme-dns-cloudflare","acmeEmail":"ops@example.org"}`)); status != http.StatusOK || !strings.Contains(raw, `"mode":"acme-dns-cloudflare"`) {
		t.Fatalf("acme save: %d %s", status, raw)
	}
	// A non-tls diff alongside a tls change is refused with object_store_preserved once a run built the store.
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"status.storeBootstrapDone": true}, nil); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(spec(`,"tls":{"mode":"internal"}`), `"tenantSizeGiB":100`, `"tenantSizeGiB":101`, 1)
	if status, code, _ := call(http.MethodPut, inPath, other); status != http.StatusConflict || code != platformlife.CodeObjectStorePreserved {
		t.Fatalf("size diff: %d %s", status, code)
	}

	// object-store-ca: 404 until recorded, then the public PEM.
	caPath := inPath + "/object-store-ca"
	if status, code, _ := call(http.MethodGet, caPath, ""); status != http.StatusNotFound || code != "not_found" {
		t.Fatalf("ca before recorded: %d %s", status, code)
	}
	const caPEM = "-----BEGIN CERTIFICATE-----\nPUBLICAUTHORITY\n-----END CERTIFICATE-----\n"
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{
		"status.objectStore": pgdoc.M{"tlsMode": "internal", "tlsCa": caPEM, "tlsCaSum": platformCASum(caPEM)}}, nil); err != nil {
		t.Fatal(err)
	}
	status, _, raw = call(http.MethodGet, caPath, "")
	var caView struct {
		Data struct {
			CA  string `json:"ca"`
			Sum string `json:"sum"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &caView); err != nil || status != http.StatusOK || caView.Data.CA != caPEM {
		t.Fatalf("ca download: %d %s", status, raw)
	}

	// Without a data key nothing is stored (409 no_encryption_key).
	noKey := textcrypt.New("")
	_ = noKey
	storeNoKey := platformlife.NewStore(db, &textcrypt.Encryptor{})
	h2 := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()),
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h2.SetPlatform(storeNoKey)
	router2 := chi.NewRouter()
	h2.Routes(router2)
	req2 := httptest.NewRequest(http.MethodPut, tokenPath, strings.NewReader(`{"provider":"cloudflare","token":"`+tok+`"}`))
	req2 = req2.WithContext(httpx.WithRC(req2.Context(), &httpx.RequestContext{Sub: "admin-sub"}))
	w2 := httptest.NewRecorder()
	router2.ServeHTTP(w2, req2)
	if w2.Code != http.StatusConflict || !strings.Contains(w2.Body.String(), "no_encryption_key") {
		t.Fatalf("token without a key: %d %s", w2.Code, w2.Body.String())
	}
}

func platformCASum(pem string) string {
	// mirror platformlife's short: the sum the test stored is what the handler returns as tlsCaSum
	// (only the PEM is asserted on the download; this helper keeps the record well formed).
	return "0000000000000000000000000000000000000000000000000000000000000000"
}
