//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"math/big"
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

// testCert is a certificate for names from notBefore to notAfter, signed by issuer (its own when issuer is nil; an
// authority's with ca), and its key, both PEM.
func testCert(t *testing.T, issuer *x509.Certificate, issuerKey *ecdsa.PrivateKey, names []string, notBefore, notAfter time.Time, ca bool) (string, string, *x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]}, DNSNames: names, NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true, IsCA: ca}
	if ca {
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	}
	if issuer == nil {
		issuer, issuerKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, issuer, &key.PublicKey, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})), c, key
}

// TestPlatformSandboxCertificate runs PUT …/certificates/sandbox against PostgreSQL: tls.mode secret is refused at
// the save until a certificate for the sandbox domain is stored, and taken after; an upload is stored sealed and the
// answer lists what it says; expired, not valid yet, a key of another certificate, another name and an authority's
// certificate as the first are each refused by name with 400 invalid_certificate, and the stored certificate stays;
// a replacement takes its place; without a blob key nothing is stored (409 no_encryption_key). No answer, audit entry
// or stored document holds a key in clear.
func TestPlatformSandboxCertificate(t *testing.T) {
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
	certs := base + "/" + id + "/certificates/sandbox"
	upload := func(chain, key string) (int, string, string) {
		b, _ := json.Marshal(map[string]string{"certificate": chain, "privateKey": key})
		return call(http.MethodPut, certs, string(b))
	}
	now := time.Now()
	_, _, ca, caKey := testCert(t, nil, nil, []string{"test issuer"}, now.Add(-48*time.Hour), now.AddDate(5, 0, 0), true)
	wild := []string{"*.sbx.example.org"}
	good, goodKey, _, _ := testCert(t, ca, caKey, wild, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)

	// No sandbox domain yet: nothing to check a certificate against.
	if status, code, _ := upload(good, goodKey); status != http.StatusConflict || code != "no_sandbox_domain" {
		t.Fatalf("an upload before the sandbox settings: %d %s", status, code)
	}
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"spec.sandbox": pgdoc.M{"placement": "shared", "nodeRange": "10.200.200.64/28",
		"proxyAddress": "10.200.200.210", "count": 1, "nodes": []string{"pve1"}, "cores": 2, "memoryMiB": 4096, "diskGiB": 40, "domain": "sbx.example.org", "tls": pgdoc.M{"mode": "selfsigned"}},
		"status": pgdoc.M{"phase": "ready", "bom": pgdoc.M{"release": cur.Release, "sha256": cur.SHA256}}}, nil); err != nil {
		t.Fatal(err)
	}
	withTLS := func(mode string, rev int64) string {
		sb, _ := json.Marshal(map[string]any{"placement": "shared", "nodeRange": "10.200.200.64/28", "proxyAddress": "10.200.200.210", "count": 1,
			"nodes": []string{"pve1"}, "cores": 2, "memoryMiB": 4096, "diskGiB": 40, "domain": "sbx.example.org", "tls": map[string]string{"mode": mode}})
		return strings.Replace(platformBody("10.200.200.1", 2, rev), `"spec":{`, `"spec":{"sandbox":`+string(sb)+`,`, 1)
	}
	if status, _, raw := call(http.MethodPut, base+"/"+id, withTLS("secret", 1)); status != http.StatusBadRequest || !strings.Contains(raw, "no certificate of yours is stored") {
		t.Fatalf("tls.mode secret with no certificate: %d %s", status, raw)
	}

	status, _, raw = upload(good, goodKey)
	var view struct {
		Data struct {
			Certificates map[string]struct {
				Fingerprint string   `json:"fingerprint"`
				DNSNames    []string `json:"dnsNames"`
				NotAfter    string   `json:"notAfter"`
			} `json:"certificates"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &view); err != nil || status != http.StatusOK || view.Data.Certificates["sandbox"].Fingerprint == "" ||
		view.Data.Certificates["sandbox"].DNSNames[0] != "*.sbx.example.org" {
		t.Fatalf("the upload: %d %s", status, raw)
	}
	stored := func() string {
		sec, err := store.Secrets(ctx, id)
		if err != nil || sec.CertificateOf("sandbox") == nil {
			t.Fatalf("the stored certificate: %+v %v", sec, err)
		}
		return sec.CertificateOf("sandbox").Fingerprint
	}
	first := stored()
	if first != view.Data.Certificates["sandbox"].Fingerprint {
		t.Fatal("the answer and the record name other certificates")
	}

	expired, expiredKey, _, _ := testCert(t, ca, caKey, wild, now.AddDate(-1, 0, 0), now.Add(-24*time.Hour), false)
	early, earlyKey, _, _ := testCert(t, ca, caKey, wild, now.Add(24*time.Hour), now.AddDate(1, 0, 0), false)
	_, otherKey, _, _ := testCert(t, ca, caKey, wild, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	other, otherNameKey, _, _ := testCert(t, ca, caKey, []string{"*.other.example.org"}, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	authority, authorityKey, _, _ := testCert(t, nil, nil, wild, now.Add(-time.Hour), now.AddDate(1, 0, 0), true)
	between, betweenKey, _, _ := testCert(t, ca, caKey, wild, now.Add(-time.Hour), now.AddDate(1, 0, 0), true)
	for _, c := range []struct{ name, chain, key, want string }{
		{"expired", expired, expiredKey, "The certificate expired on"},
		{"not valid yet", early, earlyKey, "The certificate is not valid before"},
		{"another certificate's key", good, otherKey, "The private key does not belong to the certificate"},
		{"another name", other, otherNameKey, "does not name the hosts under sbx.example.org"},
		{"an authority's certificate that signed itself", authority, authorityKey, "The certificate signed itself and is marked as a certificate authority"},
		{"another authority's certificate first", between, betweenKey, "The first certificate is a certificate authority's"},
	} {
		if status, code, raw := upload(c.chain, c.key); status != http.StatusBadRequest || code != "invalid_certificate" || !strings.Contains(raw, c.want) {
			t.Errorf("%s: %d %s %s", c.name, status, code, raw)
		}
		if got := stored(); got != first {
			t.Fatalf("%s: the refused upload replaced the stored certificate", c.name)
		}
	}

	if status, _, raw := call(http.MethodPut, base+"/"+id, withTLS("secret", 1)); status != http.StatusOK || !strings.Contains(raw, `"mode":"secret"`) {
		t.Fatalf("tls.mode secret with a stored certificate: %d %s", status, raw)
	}
	next, nextKey, _, _ := testCert(t, ca, caKey, append(wild, "sbx.example.org"), now.Add(-time.Hour), now.AddDate(2, 0, 0), false)
	if status, _, raw := upload(next, nextKey); status != http.StatusOK || stored() == first {
		t.Fatalf("the replacement: %d %s", status, raw)
	}
	// The record: sealed, nothing of a key in clear.
	var doc map[string]any
	if _, err := db.C(platformlife.SecretCollection).Get(ctx, id, &doc); err != nil {
		t.Fatal(err)
	}
	rawDoc, _ := json.Marshal(doc)
	var rawEvents []byte
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) { // the middleware writes asynchronously
		var events []pgdoc.M
		if err := db.C("auditEvent").Find(ctx, pgdoc.M{"resourceType": "PLATFORM_INSTALLATION"}, &events); err != nil {
			t.Fatal(err)
		}
		if rawEvents, _ = json.Marshal(events); strings.Contains(string(rawEvents), stored()) || time.Now().After(deadline) {
			break
		}
	}
	for _, k := range []string{goodKey, nextKey, otherKey, expiredKey} {
		line := strings.Split(k, "\n")[1]
		for what, text := range map[string]string{"the record": string(rawDoc), "the audit": string(rawEvents), "an answer": strings.Join(bodies, "\n")} {
			if strings.Contains(text, line) {
				t.Fatalf("%s holds a key in clear", what)
			}
		}
	}
	if !strings.Contains(string(rawEvents), stored()) {
		t.Errorf("no audit entry names the stored certificate's fingerprint: %s", rawEvents)
	}

	// Without a blob key (a portal key shorter than 32 characters) nothing is stored.
	store.Keys = nil
	if status, code, _ := upload(good, goodKey); status != http.StatusConflict || code != "no_encryption_key" {
		t.Fatalf("an upload without a key: %d %s", status, code)
	}
}
