package templateupdates

// The air-gapped upload of design 6.5 (v0.15.3) and the mirror host
// (PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY). Unit half: the request
// bounds and the file binding, the store's refusals and acceptance on real
// PostgreSQL (TEMPLATEUPDATES_TEST_POSTGRES), the mirror fetches and their
// no-token retry, the host validation, and the offline guarantee (a reader
// whose registry or root refresh would be touched fails the test).

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

const uploadFloor = "20261212090000"

// The offline verifier the upload tests run against: it stands in for the
// Sigstore half (no signature in a unit test) and applies exactly what the
// production verifier applies to the three artifact files: the manifest is
// the bounded catalog manifest shape (catalogLayer), its layer must BE the
// uploaded catalog.json bytes (digest + size, as verifyCatalog does) and the
// bundle must be the bundle OF THIS manifest (its subject equals the hash of
// the manifest bytes — the checkCatalogStatement comparison).
type catalogUploadVerifier struct{}

func (catalogUploadVerifier) verifyCatalog(_ context.Context, raw catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	if err := checkCatalogLayer(raw.Manifest, raw.Document, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes); err != nil {
		return nil, catalogSigningTimes{}, catalogCode("catalog_signature_invalid")
	}
	var b struct {
		Subject string `json:"subject"`
	}
	if json.Unmarshal(raw.Bundle, &b) != nil || b.Subject != catalogDigest(raw.Manifest) {
		return nil, catalogSigningTimes{}, catalogCode("catalog_signature_invalid")
	}
	d, err := parseCatalogDocument(raw.Document)
	if err != nil {
		return nil, catalogSigningTimes{}, err
	}
	return d, catalogSigningTimes{NotBefore: d.GeneratedAt.Add(-time.Minute), Verified: []time.Time{d.GeneratedAt}}, nil
}

// uploadExample is one serial's three artifact files, exactly the producer's
// layout: a real OCI 1.0 manifest (the artifact type in config.mediaType,
// one titled layer) carrying the producer's org.opencontainers.image.created
// annotation, plus the sigstore-shaped bundle whose subject attests the
// manifest digest. The annotation is a push-time value that is NOT
// derivable from catalog.json, so nothing may recompute the manifest.
func uploadExample(t *testing.T, serial string) catalogBytes {
	t.Helper()
	stamp, ok := catalogStamp(serial)
	if !ok {
		t.Fatal("bad test serial")
	}
	doc := mutate(t, catalogFixture(t), func(m map[string]any) { m["serial"] = serial; m["generated_at"] = stamp.Format(time.RFC3339) })
	created := stamp.UTC().Format(time.RFC3339)
	manifest := Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest,
		Config: &Descriptor{MediaType: catalogArtifactType},
		Layers: []Descriptor{{MediaType: catalogLayerType, Digest: catalogDigest(doc), Size: int64(len(doc)),
			Annotations: map[string]string{annotationTitle: "catalog.json", "org.opencontainers.image.created": created}}}}
	m, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return catalogBytes{Manifest: m, Document: doc, Bundle: []byte(`{"subject":"` + catalogDigest(m) + `"}`)}
}

// uploadDB is one ensured store with the upload verifier plus its audit table.
func uploadDB(t *testing.T) (*pgdoc.DB, catalogStore) {
	t.Helper()
	db, _ := pgFixture(t)
	if err := db.C("auditEvent").Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := catalogStore{db: db, policy: catalogPolicy{mode: catalogFollow, floor: uploadFloor}, verifier: catalogUploadVerifier{}}
	if err := s.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db, s
}

func uploadRequest(raw catalogBytes) catalogUploadRequest {
	return catalogUploadRequest{
		DocumentB64: base64.StdEncoding.EncodeToString(raw.Document),
		ManifestB64: base64.StdEncoding.EncodeToString(raw.Manifest),
		BundleB64:   base64.StdEncoding.EncodeToString(raw.Bundle),
	}
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// An accepted upload stores exactly what a fetch stores (the last-good bytes
// and the high-water mark), reports the source as "uploaded" with the actor
// and time on GET catalog, and writes one operator audit event. The accepted
// manifest carries the producer's created annotation, which no code could
// derive from the catalog.
func TestPGCatalogUploadAccepted(t *testing.T) {
	db, s := uploadDB(t)
	raw := uploadExample(t, "20261212100000")
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(raw)); err != nil {
		t.Fatal(err)
	}
	state, err := s.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if state.LastGood == nil {
		t.Fatalf("state: %+v", state)
	}
	if !strings.Contains(string(state.LastGood.Manifest), "org.opencontainers.image.created") {
		t.Fatalf("stored manifest lost the created annotation: %s", state.LastGood.Manifest)
	}
	if doc, err := parseCatalogDocument(state.LastGood.Document); err != nil || doc.Serial != "20261212100000" {
		t.Fatalf("last-good document: %v %+v", err, doc)
	}
	if string(state.LastGood.Bundle) != string(raw.Bundle) {
		t.Fatalf("last-good bundle: %q", state.LastGood.Bundle)
	}
	// The accepted mark is the digest of the uploaded manifest bytes — the
	// attested digest, `oras manifest fetch ...@<digest>` — not of the document.
	want := catalogDigest(raw.Manifest)
	if state.Highest.Serial != "20261212100000" || state.Highest.Digest != want {
		t.Fatalf("mark: %+v want sha256 of the manifest %s", state.Highest, want)
	}
	if state.LastUpload == nil || state.LastUpload.Actor != "operator" {
		t.Fatalf("no upload mark: %+v", state.LastUpload)
	}
	if _, err := time.Parse(time.RFC3339, state.LastUpload.At); err != nil {
		t.Fatalf("upload time: %v", err)
	}
	r := &CatalogReader{store: s, now: time.Now,
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return catalogBytes{}, catalogCode("catalog_unreachable")
		})}
	st, err := r.CatalogStatus(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Source != "uploaded" || st.Serial != "20261212100000" || st.Digest != want {
		t.Fatalf("status: source %q serial %q digest %q want %q", st.Source, st.Serial, st.Digest, want)
	}
	if st.LastUpload == nil || st.LastUpload.Actor != "operator" {
		t.Fatalf("status upload mark: %+v", st.LastUpload)
	}
	var events []audit.AuditEvent
	if err := s.db.C("auditEvent").Find(t.Context(), nil, &events); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Action == "template_catalog.uploaded" {
			found = true
			if e.ResourceID != catalogRow || e.ResourceType == "" ||
				e.ResourceMetadata == nil || e.ResourceMetadata["source"] != "uploaded" {
				t.Fatalf("audit event: %+v", e)
			}
		}
	}
	if !found {
		t.Fatal("no template_catalog.uploaded audit event")
	}
	_ = db
}

// The three files are bound together with the fetch path's own checks
// (checkCatalogManifest / checkCatalogLayer) before any verification: a
// manifest past the fetch path's size bound, a manifest that is not the
// catalog manifest shape, a layer that is not the uploaded catalog.json and
// a bundle of another manifest are all refused, and nothing is stored.
func TestCatalogUploadBinding(t *testing.T) {
	// Unit half: the binding refusals come from the binding itself, not from
	// a verifier. Each bad input fails the binding's own check (the shared
	// fetch-path helpers), so removing a check fails here: an oversized
	// manifest, a manifest that is not the catalog artifact shape, and a
	// layer that is not the uploaded catalog.json. The digest binding of the
	// bundle's subject is the verifier's own check (checkCatalogStatement in
	// production; the stub verifier here) and is exercised through the store
	// below.
	raw := uploadExample(t, "20261212100000")
	// Pad the layer's digest hex (a manifest field no shape check reads) so
	// the bytes are past the manifest bound: only the bound can refuse.
	padded := mutate(t, raw.Manifest, func(m map[string]any) {
		l := m["layers"].([]any)[0].(map[string]any)
		d := l["digest"].(string)
		l["digest"] = strings.TrimSuffix(d, ":") + strings.Repeat("0", catalogManifestLimit)
	})
	if int64(len(padded)) <= catalogManifestLimit {
		t.Fatalf("the padding did not pass the bound: %d", len(padded))
	}
	if _, err := uploadedBytes(padded, raw.Document, raw.Bundle); !errors.Is(err, errCatalogUpload) {
		t.Errorf("oversized manifest accepted: %v", err)
	}
	// The shared manifest check with a named reference (what the serial
	// reset's digest names): a manifest that does not hash to it is refused.
	if err := checkCatalogManifest(raw.Manifest, catalogDigest([]byte("another manifest"))); err == nil {
		t.Error("manifest hashing to another reference accepted")
	}
	if err := checkCatalogManifest(raw.Manifest, catalogDigest(raw.Manifest)); err != nil {
		t.Errorf("the manifest's own reference refused: %v", err)
	}
	wrongKind := mutate(t, raw.Manifest, func(m map[string]any) {
		m["config"].(map[string]any)["mediaType"] = catalogBundleType
	})
	if _, err := uploadedBytes(wrongKind, raw.Document, raw.Bundle); err == nil || err.Error() != "catalog_invalid_manifest" {
		t.Errorf("manifest of another artifact type: %v", err)
	}
	// The shape refusal keeps the shared check's own code (the service maps
	// it 400); the generic upload code is reserved for the layer binding.
	if err := checkCatalogLayer(wrongKind, raw.Document, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes); err == nil || err.Error() != "catalog_invalid_manifest" {
		t.Errorf("malformed manifest refusal code: %v", err)
	}
	wrongDoc := mutate(t, raw.Document, func(m map[string]any) { m["serial"] = "20261212093000" })
	if _, err := uploadedBytes(raw.Manifest, wrongDoc, raw.Bundle); !errors.Is(err, errCatalogUpload) {
		t.Errorf("layer of another catalog.json accepted: %v", err)
	}
	if _, err := uploadedBytes(raw.Manifest, raw.Document, raw.Bundle); err != nil {
		t.Errorf("the well-formed triple refused: %v", err)
	}
	// Store half: the subject binding (a bundle of another manifest) and the
	// layer binding (the layer names another catalog.json of the same
	// length) each reach the store refused, and nothing is stored.
	_, s := uploadDB(t)
	twin := uploadExample(t, "20261212093000")
	m := mutate(t, twin.Manifest, func(m map[string]any) {
		l := m["layers"].([]any)[0].(map[string]any)
		l["digest"] = catalogDigest(twin.Document)
		l["size"] = float64(len(raw.Document))
	})
	tampered := catalogBytes{Manifest: m, Document: raw.Document, Bundle: []byte(`{"subject":"` + catalogDigest(m) + `"}`)}
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(tampered)); err == nil {
		t.Error("manifest layer of another catalog.json accepted")
	}
	swapped := catalogBytes{Manifest: raw.Manifest, Document: raw.Document,
		Bundle: []byte(`{"subject":"` + catalogDigest([]byte(`{"other":"manifest"}`)) + `"}`)}
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(swapped)); err == nil {
		t.Error("bundle of another manifest accepted")
	}
	state, err := s.read(t.Context())
	if err != nil || state.Highest.Serial != uploadFloor || state.LastGood != nil {
		t.Fatalf("a refused upload wrote state: %+v %v", state, err)
	}
}

// The upload refuses exactly what a fetch refuses — the store policy's
// decisions through the real floor, downgrade, equivocation and the local
// revocation list — and never stores anything when it refuses.
func TestPGCatalogUploadRefusals(t *testing.T) {
	for _, tc := range []struct{ name, serial, want string }{
		{"below the floor", "20261211090000", "catalog_below_floor"},
		{"downgrade", "20261212100000", "catalog_downgrade"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s := uploadDB(t)
			newer := uploadExample(t, "20261212110000")
			if _, _, err := s.upload(t.Context(), "operator", uploadRequest(newer)); err != nil {
				t.Fatal(err)
			}
			candidate := uploadExample(t, tc.serial)
			if _, _, err := s.upload(t.Context(), "operator", uploadRequest(candidate)); err == nil || err.Error() != tc.want {
				t.Fatalf("want %s: %v", tc.want, err)
			}
			state, _ := s.read(t.Context())
			if state.Highest.Serial != "20261212110000" {
				t.Fatal("a refused upload moved the high-water mark")
			}
		})
	}
	t.Run("equivocation", func(t *testing.T) {
		_, s := uploadDB(t)
		newer := uploadExample(t, "20261212100000")
		if _, _, err := s.upload(t.Context(), "operator", uploadRequest(newer)); err != nil {
			t.Fatal(err)
		}
		twin := uploadExample(t, "20261212100000")
		twin.Document = mutate(t, twin.Document, func(m map[string]any) {
			m["source"] = map[string]any{"repository": "mutex-solutions/proxcloud", "commit": strings.Repeat("e", 40),
				"run_ref": "https://github.com/mutex-solutions/proxcloud/actions/runs/789"}
		})
		// Equivocation is the verifier's refusal (same serial, another
		// document), so this twin needs a manifest and bundle of its own.
		twin.Manifest = mutate(t, twin.Manifest, func(m map[string]any) {
			l := m["layers"].([]any)[0].(map[string]any)
			l["digest"] = catalogDigest(twin.Document)
		})
		twin.Bundle = []byte(`{"subject":"` + catalogDigest(twin.Manifest) + `"}`)
		if _, _, err := s.upload(t.Context(), "operator", uploadRequest(twin)); err == nil || err.Error() != "catalog_equivocation" {
			t.Fatalf("want catalog_equivocation: %v", err)
		}
	})
	t.Run("revoked locally", func(t *testing.T) {
		_, s := uploadDB(t)
		older := uploadExample(t, uploadFloor)
		// The revocation record names the manifest digest (what a serial reset
		// would have retired for it).
		if _, err := s.db.C(catalogRevokedCollection).InsertOne(t.Context(), struct {
			ID string `json:"id"`
			catalogRecoveryEvent
		}{catalogDigest(older.Manifest), catalogRecoveryEvent{Action: "template_catalog.serial_reset", Actor: "operator"}}); err != nil {
			t.Fatal(err)
		}
		// The revocation check fires before the serial policy, so the revoked
		// digest is refused with its own code even below the stored serial.
		if _, _, err := s.upload(t.Context(), "operator", uploadRequest(older)); err == nil || err.Error() != "catalog_revoked_locally" {
			t.Fatalf("revoked digest accepted: %v", err)
		}
	})
}

// The request bounds: not base64, empty, or over the byte limits — for all
// three fields, and for a manifest past the fetch path's manifest bound.
func TestCatalogUploadRequestBounds(t *testing.T) {
	raw := uploadExample(t, uploadFloor)
	ok := uploadRequest(raw)
	if _, err := ok.bytes(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]catalogUploadRequest{
		"not base64":       {DocumentB64: "!!!", ManifestB64: ok.ManifestB64, BundleB64: ok.BundleB64},
		"empty catalog":    {DocumentB64: "", ManifestB64: ok.ManifestB64, BundleB64: ok.BundleB64},
		"empty manifest":   {DocumentB64: ok.DocumentB64, ManifestB64: "", BundleB64: ok.BundleB64},
		"empty bundle":     {DocumentB64: ok.DocumentB64, ManifestB64: ok.ManifestB64, BundleB64: ""},
		"catalog too big":  {DocumentB64: b64(make([]byte, maxCatalogBytes+1)), ManifestB64: ok.ManifestB64, BundleB64: ok.BundleB64},
		"manifest too big": {DocumentB64: ok.DocumentB64, ManifestB64: b64(make([]byte, catalogManifestLimit+1)), BundleB64: ok.BundleB64},
		"bundle too big":   {DocumentB64: ok.DocumentB64, ManifestB64: ok.ManifestB64, BundleB64: b64(make([]byte, catalogBundleLimit+1))},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := bad.bytes(); !errors.Is(err, errCatalogUpload) {
				t.Fatalf("want catalog_invalid_upload: %v", err)
			}
		})
	}
}

// The mode interaction: the pin rule still applies to an upload (the pin
// names the manifest digest), and "off" stays inert (catalog_disabled before
// anything is read or written).
func TestPGCatalogUploadModes(t *testing.T) {
	db, s := uploadDB(t)
	raw := uploadExample(t, "20261212100000")
	pinned := catalogStore{db: db, policy: catalogPolicy{mode: catalogPinned, pin: catalogDigest(raw.Manifest), floor: uploadFloor}, verifier: catalogUploadVerifier{}}
	if _, _, err := pinned.upload(t.Context(), "operator", uploadRequest(raw)); err != nil {
		t.Fatal(err)
	}
	other := uploadExample(t, "20261212110000")
	if _, _, err := pinned.upload(t.Context(), "operator", uploadRequest(other)); err == nil || err.Error() != "catalog_pin_mismatch" {
		t.Fatalf("pin not enforced on upload: %v", err)
	}
	off := catalogStore{db: db, policy: catalogPolicy{mode: catalogOff, floor: uploadFloor}, verifier: catalogUploadVerifier{}}
	if _, _, err := off.upload(t.Context(), "operator", uploadRequest(raw)); err == nil || err.Error() != "catalog_disabled" {
		t.Fatalf("off mode: %v", err)
	}
	state, err := s.read(t.Context())
	if err != nil || state.Highest.Serial != "20261212100000" {
		t.Fatalf("off or pinned upload wrote state: %+v %v", state, err)
	}
}

// The acceptance ran the display-baseline writer: it commits in the same
// transaction as the state and the audit (a refused upload leaves it behind
// nowhere, as the refusal tests above check the state side).
func TestPGCatalogUploadDisplayBaseline(t *testing.T) {
	_, s := uploadDB(t)
	raw := uploadExample(t, "20261212100000")
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(raw)); err != nil {
		t.Fatal(err)
	}
	var baselines []catalogDisplayBaseline
	if err := s.db.C(catalogDisplayCollection).Find(t.Context(), nil, &baselines); err != nil {
		t.Fatal(err)
	}
	if len(baselines) == 0 {
		t.Fatal("the upload did not run the display baseline writer")
	}
}

// ── the mirror host ────────────────────────────────────────────────────────

func TestValidateCatalogRegistryHost(t *testing.T) {
	for _, ok := range []string{"", "ghcr.io", "mirror.internal", "registry.example.com:5000", "a-b.c.example.org", "a.example.com:65535",
		"10.0.0.1", "10.0.0.1:5000", "255.255.255.255:65535", "[fd00::1]", "[2001:db8::1]:5000"} {
		if err := ValidateCatalogRegistryHost(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"https://ghcr.io", "ghcr.io/path", "user:pass@ghcr.io", "ghcr.io/", "-ghcr.io", "ghcr.io:", "ghcr.io:0", "ghcr.io:65536", "ghcr.io:99999",
		"256.0.0.1", "10.0.0", "10.0.0.1.", "10.0.0.1:99999", "[fd00::1", "fd00::1", "[fd00::1]:0", "https://10.0.0.1", "ghcr.io:5000/x",
		"ghcr..io", "GHCR.IO", "ghcr.io.", " ghcr.io", "ghcr", "localhost", "10.0.0.1:5000/path",
		// The IP literals go through net/netip: octets over 255, an IPv4
		// literal in the brackets, a zone and a mapped v6 are not addresses.
		"256.0.0.01", "[1.2.3.4]", "[abc]", "[fd00::1%eth0]", "[fe80::1%25eth0]", "[::ffff:1.2.3.4]", "[::ffff:1.2.3.4]:5000"} {
		if err := ValidateCatalogRegistryHost(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A configured mirror takes every catalog request (token, manifests, blobs)
// to its own host, with the token service set to it.
func TestCatalogMirrorFetchGoesToMirrorHost(t *testing.T) {
	doc := catalogFixture(t)
	manifest := catalogTestManifest(t, doc)
	bundle := []byte(`{"test":"fixture only"}`)
	bundleManifest, err := json.Marshal(Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest, Config: &Descriptor{MediaType: catalogBundleType}, Layers: []Descriptor{layer("bundle.json", catalogBundleLayerType, bundle)}})
	if err != nil {
		t.Fatal(err)
	}
	const host = "mirror.internal:5000"
	base := "/v2/" + catalogRepository
	calls := map[string]int{}
	reg := catalogRegistry{host: host, transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
		calls[req.URL.Path]++
		if req.URL.Scheme != "https" || req.URL.Host != host {
			t.Fatalf("request left the mirror: %s", req.URL)
		}
		if req.URL.Path == "/token" {
			if q := req.URL.Query(); q.Get("service") != host || q.Get("scope") != "repository:"+catalogRepository+":pull" || len(q) != 2 {
				t.Fatalf("token request: %v", q)
			}
			return catalogReply(req, []byte(`{"token":"anonymous-example"}`), 200), nil
		}
		if req.Header.Get("Authorization") != "Bearer anonymous-example" {
			t.Fatalf("expected the mirror's token: %q", req.Header.Get("Authorization"))
		}
		switch {
		case req.URL.Path == base+"/manifests/v1", req.URL.Path == base+"/manifests/"+catalogDigest(manifest):
			return catalogReply(req, manifest, 200), nil
		case req.URL.Path == base+"/manifests/v1-20261211093000-bundle", req.URL.Path == base+"/manifests/"+catalogDigest(bundleManifest):
			return catalogReply(req, bundleManifest, 200), nil
		case req.URL.Path == base+"/blobs/"+catalogDigest(doc):
			return catalogReply(req, doc, 200), nil
		case req.URL.Path == base+"/blobs/"+catalogDigest(bundle):
			return catalogReply(req, bundle, 200), nil
		}
		t.Fatalf("unexpected path %s", req.URL.Path)
		return nil, nil
	})}
	got, err := reg.fetch(t.Context(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Document) != string(doc) || string(got.Bundle) != string(bundle) {
		t.Fatal("changed bytes")
	}
	if calls["/token"] != 1 || calls[base+"/manifests/v1"] != 1 || calls[base+"/manifests/"+catalogDigest(manifest)] != 1 ||
		calls[base+"/manifests/v1-20261211093000-bundle"] != 1 || calls[base+"/manifests/"+catalogDigest(bundleManifest)] != 1 ||
		calls[base+"/blobs/"+catalogDigest(doc)] != 1 || calls[base+"/blobs/"+catalogDigest(bundle)] != 1 {
		t.Fatalf("mirror calls: %v", calls)
	}
}

// A mirror that needs no token answers the anonymous /token request with
// non-200; the fetches then run without a bearer (anonymous pull).
func TestCatalogMirrorAnonymousNoToken(t *testing.T) {
	doc := catalogFixture(t)
	manifest := catalogTestManifest(t, doc)
	bundle := []byte(`{"test":"fixture only"}`)
	bundleManifest, err := json.Marshal(Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest, Config: &Descriptor{MediaType: catalogBundleType}, Layers: []Descriptor{layer("bundle.json", catalogBundleLayerType, bundle)}})
	if err != nil {
		t.Fatal(err)
	}
	base := "/v2/" + catalogRepository
	reg := catalogRegistry{host: "mirror.internal", transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "mirror.internal" || req.URL.Scheme != "https" {
			t.Fatalf("request left the mirror: %s", req.URL)
		}
		if req.URL.Path == "/token" {
			return catalogReply(req, nil, 404), nil
		}
		if req.Header.Get("Authorization") != "" {
			t.Fatal("a bearer reached a no-token mirror")
		}
		switch req.URL.Path {
		case base + "/manifests/v1", base + "/manifests/" + catalogDigest(manifest),
			base + "/manifests/v1-20261211093000-bundle", base + "/manifests/" + catalogDigest(bundleManifest):
			if strings.Contains(req.URL.Path, "-bundle") || req.URL.Path[len(base+"/manifests/"):] == catalogDigest(bundleManifest) {
				return catalogReply(req, bundleManifest, 200), nil
			}
			return catalogReply(req, manifest, 200), nil
		case base + "/blobs/" + catalogDigest(doc):
			return catalogReply(req, doc, 200), nil
		case base + "/blobs/" + catalogDigest(bundle):
			return catalogReply(req, bundle, 200), nil
		}
		t.Fatalf("unexpected path %s", req.URL.Path)
		return nil, nil
	})}
	got, err := reg.fetch(t.Context(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Document) != string(doc) || string(got.Bundle) != string(bundle) {
		t.Fatal("changed bytes")
	}
}

// A mirror that does not serve the package at all still answers the ordinary
// catalog_unreachable (the token step, then the anonymous pointer read).
func TestCatalogMirrorMissingPackage(t *testing.T) {
	calls := 0
	reg := catalogRegistry{host: "mirror.internal", transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return catalogReply(req, nil, 404), nil
	})}
	if _, err := reg.fetch(t.Context(), "v1"); err == nil || err.Error() != "catalog_unreachable" {
		t.Fatalf("want catalog_unreachable: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls: %d", calls)
	}
}

// A reader built with a mirror shows it as the fetch source on GET catalog;
// a bad host is a start error; the fetch client itself uses it.
func TestNewCatalogReaderMirror(t *testing.T) {
	r, err := newCatalogReader(CatalogConfig{Mode: "follow", Registry: "mirror.internal:5000"}, catalogSerialFloorPlaceholder)
	if err != nil || r == nil {
		t.Fatalf("mirror reader: %v %v", r, err)
	}
	if r.mirror != "mirror.internal:5000" {
		t.Fatalf("mirror not carried: %+v", r)
	}
	if reg, ok := r.registry.(catalogRegistry); !ok || reg.host != "mirror.internal:5000" {
		t.Fatal("the fetch client does not use the mirror")
	}
	if _, err = newCatalogReader(CatalogConfig{Mode: "follow", Registry: "https://ghcr.io"}, catalogSerialFloorPlaceholder); err == nil {
		t.Fatal("a mirror host with a scheme was accepted")
	}
	// An air-gapped mirror addressed by IP is fine; a bare IPv6 literal
	// without brackets is not (a scheme-relative URL would read it as a port).
	if _, err = newCatalogReader(CatalogConfig{Mode: "follow", Registry: "[fd00::1]:5000"}, catalogSerialFloorPlaceholder); err != nil {
		t.Fatalf("bracketed IPv6 mirror: %v", err)
	}
	if _, err = newCatalogReader(CatalogConfig{Mode: "follow", Registry: "fd00::1"}, catalogSerialFloorPlaceholder); err == nil {
		t.Fatal("a bare IPv6 literal was accepted")
	}
	// The status shows the mirror only for a reader that fetches: the
	// placeholder floor serves the built-in list and reports nothing.
	db, _ := pgFixture(t)
	if r, err = newCatalogReader(CatalogConfig{Mode: "follow", Registry: "mirror.internal", DB: db}, uploadFloor); err != nil || r == nil {
		t.Fatalf("real-floor mirror reader: %v %v", r, err)
	}
	r.registry = catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
		return catalogBytes{}, catalogCode("catalog_unreachable")
	})
	st, err := r.CatalogStatus(t.Context(), false)
	if err != nil || st.Registry != "mirror.internal" {
		t.Fatalf("status: %+v %v", st, err)
	}
}

// The air-gapped serial reset (design 6.3 last sentence): a site that cannot
// reach the registry supplies the target catalog+manifest+bundle in the reset
// request. The target passes the full policy except the downgrade rule; the
// existing digest-named (fetched) behaviour is untouched
// (TestPGCatalogRecovery).
func TestPGCatalogRecoveryUploadedTarget(t *testing.T) {
	_, s := uploadDB(t)
	ctx := t.Context()
	bad := uploadExample(t, "20261212093000")
	current := uploadExample(t, "20261212110000")
	// The bad catalog went in through the fetch path, so the reset retires
	// its manifest digest like TestPGCatalogRecovery; the upload target is
	// the floor catalog, supplied as bytes.
	if _, _, err := s.acceptWithTimes(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.upload(ctx, "operator", uploadRequest(current)); err != nil {
		t.Fatal(err)
	}
	target := uploadExample(t, uploadFloor)
	r := &CatalogReader{store: s, now: time.Now, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
		t.Fatal("the uploaded reset made a registry request")
		return catalogBytes{}, nil
	})}
	svc := &Service{Catalog: r}
	stored, err := s.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := CatalogResetRequest{
		Highest:       CatalogRecoveryMark{Serial: stored.Highest.Serial, Digest: stored.Highest.Digest},
		ConfirmSerial: stored.Highest.Serial,
		Digest:        catalogDigest(target.Manifest),
		Reason:        "restore the verified snapshot offline",
		DocumentB64:   b64(target.Document),
		ManifestB64:   b64(target.Manifest),
		BundleB64:     b64(target.Bundle),
	}
	res, err := svc.ResetCatalogSerial(ctx, "admin", req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Serial != uploadFloor {
		t.Fatalf("reset target: %+v", res)
	}
	state, err := s.read(ctx)
	if err != nil || state.Highest.Serial != uploadFloor || state.LastGood == nil || string(state.LastGood.Bundle) != string(target.Bundle) {
		t.Fatalf("state: %+v %v", state, err)
	}
	if _, _, err := s.lastGood(ctx); err != nil {
		t.Fatalf("last good after the reset: %v", err)
	}
	// The target itself is NOT on the revocation list (only the retired one).
	var row pgdoc.M
	if ok, err := s.db.C(catalogRevokedCollection).Get(ctx, catalogDigest(target.Manifest), &row); err != nil || ok {
		t.Fatalf("the target itself must not be revoked: %v %v", ok, err)
	}
	// The upload of the just-retired CURRENT digest is refused.
	if _, _, err := s.upload(ctx, "operator", uploadRequest(current)); err == nil || err.Error() != "catalog_revoked_locally" {
		t.Fatalf("retired digest accepted: %v", err)
	}
	// A manifest whose layer is not the presented catalog.json is refused
	// with the fixed code, and the state is untouched (the full policy except
	// only the downgrade). Its digest still names the manifest it IS: the
	// binding check fires on the layer, before the verifier's own check.
	newer := uploadExample(t, "20261212100000")
	mismatch := CatalogResetRequest{
		Highest:       CatalogRecoveryMark{Serial: uploadFloor, Digest: catalogDigest(target.Manifest)},
		ConfirmSerial: uploadFloor,
		Digest:        catalogDigest(newer.Manifest),
		Reason:        "restore",
		DocumentB64:   b64(newer.Document),
		ManifestB64:   b64(newer.Manifest),
		BundleB64:     b64(newer.Bundle),
	}
	mismatch.ManifestB64 = b64(mutate(t, newer.Manifest, func(m map[string]any) {
		l := m["layers"].([]any)[0].(map[string]any)
		l["digest"] = catalogDigest([]byte("not the catalog"))
	}))
	if _, err := svc.ResetCatalogSerial(ctx, "admin", mismatch); err == nil {
		t.Fatal("manifest layer of another catalog accepted")
	} else if le, ok := err.(*LifecycleError); !ok || le.Code != "catalog_invalid_upload" {
		t.Fatalf("manifest layer of another catalog: %v", err)
	}
	// A tampered bundle (attesting nothing) is refused by the verifier.
	tampered := CatalogResetRequest{
		Highest:       CatalogRecoveryMark{Serial: uploadFloor, Digest: catalogDigest(target.Manifest)},
		ConfirmSerial: uploadFloor,
		Digest:        catalogDigest(newer.Manifest),
		Reason:        "restore",
		DocumentB64:   b64(newer.Document),
		ManifestB64:   b64(newer.Manifest),
		BundleB64:     b64([]byte("tampered")),
	}
	if _, err := svc.ResetCatalogSerial(ctx, "admin", tampered); err == nil {
		t.Fatal("bad-signature uploaded target accepted")
	} else if le, ok := err.(*LifecycleError); !ok || le.Status != http.StatusConflict || le.Code != "catalog_signature_invalid" {
		t.Fatalf("bad-signature uploaded target: %v", err)
	}
	state, _ = s.read(ctx)
	if state.Highest.Serial != uploadFloor {
		t.Fatalf("the refused reset changed the state: %+v", state.Highest)
	}
}

// Finding 1: a pinned upload of an older pin takes the pinned policy's own
// branch of nextMark (it keeps the higher mark instead of refusing), so the
// acceptance must store that mark — not the older candidate — or it lowers
// the high-water mark and re-opens downgrades for a later follow-mode read.
func TestPGCatalogUploadPinnedDoesNotLowerMark(t *testing.T) {
	db, follow := uploadDB(t)
	ctx := t.Context()
	s3 := uploadExample(t, "20261212110000")
	if _, _, err := follow.upload(ctx, "operator", uploadRequest(s3)); err != nil {
		t.Fatal(err)
	}
	// The follow reader accepts the newer serial: the mark is S3.
	afterS3, err := follow.read(ctx)
	if err != nil || afterS3.Highest.Serial != "20261212110000" {
		t.Fatalf("mark after S3: %+v %v", afterS3.Highest, err)
	}
	// The site now deliberately follows one older pin (S1).
	pinned := catalogStore{db: db, policy: catalogPolicy{mode: catalogPinned, pin: catalogDigest(uploadExample(t, uploadFloor).Manifest), floor: uploadFloor}, verifier: catalogUploadVerifier{}}
	if _, _, err := pinned.upload(ctx, "operator", uploadRequest(uploadExample(t, uploadFloor))); err != nil {
		t.Fatal(err)
	}
	state, err := pinned.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Highest.Serial != "20261212110000" {
		t.Fatalf("pinned upload of an older pin lowered the mark: %+v", state.Highest)
	}
	// The last-good is the uploaded pin (what an air-gapped pinned site runs
	// on), and the stored upload proof still names it.
	if state.LastGood == nil || state.LastUpload == nil {
		t.Fatalf("state: %+v", state)
	}
	if d, err := parseCatalogDocument(state.LastGood.Document); err != nil || d.Serial != uploadFloor {
		t.Fatalf("last-good: %v %+v", err, d)
	}
	// The lowered mark would have let S2 (between the pin and the mark)
	// through; with the mark kept, an upload and a fetch of it are downgrade
	// refusals.
	s2 := uploadExample(t, "20261212103000")
	if _, _, err := follow.upload(ctx, "operator", uploadRequest(s2)); err == nil || err.Error() != "catalog_downgrade" {
		t.Fatalf("S2 after the pinned upload: %v", err)
	}
	// The registry fetch of S2 is refused like the upload (the reader's
	// acceptance runs verifyAndCheck through its singleflight; a bare
	// read() never joins without a running worker, so the refusal is
	// asserted on the exact acceptance the worker performs).
	if _, _, err := follow.acceptWithTimes(ctx, s2); err == nil || err.Error() != "catalog_downgrade" {
		t.Fatalf("a registry fetch of S2 after the pinned upload: %v", err)
	}
}

// Finding 3: the refusals of an upload (and of an uploaded reset target)
// keep the documented fixed codes and statuses — 400 for a malformed
// body/upload, 409 for a policy or verification refusal — and one refusal is
// audited with the actor, the refusal code and the candidate's serial and
// digest when known, never raw bytes.
func TestPGCatalogUploadServiceRefusalCodes(t *testing.T) {
	db, s := uploadDB(t)
	// The accepted catalog first, so the downgrade below is refused against
	// it; the refusal's FAILURE event is asserted in the database.
	accepted := uploadExample(t, "20261212100000")
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(accepted)); err != nil {
		t.Fatal(err)
	}
	// A LOWER candidate is what nextMark refuses as a downgrade (an
	// accepted-but-older one keeps the mark, which the pinned test below
	// covers): strictly between the floor and the accepted serial.
	downgrade := uploadExample(t, "20261212095000")
	for _, tc := range []struct {
		name   string
		req    CatalogUploadRequest
		status int
		code   string
	}{
		{
			name:   "not base64",
			req:    CatalogUploadRequest{DocumentB64: "!!!", ManifestB64: "eA==", BundleB64: "eA=="},
			status: http.StatusBadRequest,
			code:   "catalog_invalid_upload",
		},
		{
			name:   "empty field",
			req:    CatalogUploadRequest{DocumentB64: b64([]byte("x")), ManifestB64: "", BundleB64: "eA=="},
			status: http.StatusBadRequest,
			code:   "catalog_invalid_upload",
		},
		{
			// The wrong artifact type is refused by the binding's shape check
			// with its own code (400: the uploaded body is malformed).
			name: "manifest of another artifact type",
			req: func() CatalogUploadRequest {
				bad := uploadExample(t, "20261212110000")
				bad.Manifest = mutate(t, bad.Manifest, func(m map[string]any) { m["config"].(map[string]any)["mediaType"] = catalogBundleType })
				q := uploadRequest(bad)
				return CatalogUploadRequest{DocumentB64: q.DocumentB64, ManifestB64: q.ManifestB64, BundleB64: q.BundleB64}
			}(),
			status: http.StatusBadRequest,
			code:   "catalog_invalid_manifest",
		},
		{
			name: "downgrade",
			req: func() CatalogUploadRequest {
				q := uploadRequest(downgrade)
				return CatalogUploadRequest{DocumentB64: q.DocumentB64, ManifestB64: q.ManifestB64, BundleB64: q.BundleB64}
			}(),
			status: http.StatusConflict,
			code:   "catalog_downgrade",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The reader is built around the same store, as in production;
			// its refresh callback must NOT fire for an upload refusal (the
			// refusal is the store's own operator event, asserted in the
			// database in the test below).
			r := &CatalogReader{store: s, now: time.Now,
				registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
					return catalogBytes{}, catalogCode("catalog_unreachable")
				})}
			var refusals []CatalogStatus
			r.audit = func(st CatalogStatus) {
				if st.Refusal != "" {
					refusals = append(refusals, st)
				}
			}
			svc := &Service{Catalog: r}
			_, err := svc.UploadCatalog(t.Context(), "operator", tc.req)
			le, ok := err.(*LifecycleError)
			if !ok {
				t.Fatalf("want a fixed LifecycleError: %v", err)
			}
			if le.Status != tc.status || le.Code != tc.code {
				t.Fatalf("status %d code %q; want %d %q", le.Status, le.Code, tc.status, tc.code)
			}
			if len(refusals) != 0 {
				t.Fatalf("an upload refusal went through the refresh callback: %+v", refusals)
			}
		})
	}
	_ = db
}

// Finding 1: the refusal of an upload is audited as one operator FAILURE
// event of the SAME action (template_catalog.uploaded) — the real actor, the
// fixed refusal code and the candidate's serial and manifest digest when the
// document parsed — never a system event and never raw bytes.
func TestPGCatalogUploadRefusalAuditEvent(t *testing.T) {
	db, s := uploadDB(t)
	// One accepted upload, then a refusal of a candidate (catalog_downgrade:
	// parsed and verified, so its serial and digest are known).
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(uploadExample(t, "20261212100000"))); err != nil {
		t.Fatal(err)
	}
	downgrade := uploadExample(t, "20261212095000")
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(downgrade)); err == nil || err.Error() != "catalog_downgrade" {
		t.Fatalf("want catalog_downgrade: %v", err)
	}
	// A refusal before anything parses (a malformed field): no candidate.
	if _, _, err := s.upload(t.Context(), "operator", catalogUploadRequest{DocumentB64: "!!!", ManifestB64: "eA==", BundleB64: "eA=="}); err == nil || err.Error() != "catalog_invalid_upload" {
		t.Fatalf("want catalog_invalid_upload: %v", err)
	}
	// A refusal at verification (another manifest's bundle): the manifest
	// digest is recorded, never the unverified serial.
	unsigned := uploadExample(t, "20261212110000")
	unsigned.Bundle = uploadExample(t, "20261212120000").Bundle
	if _, _, err := s.upload(t.Context(), "operator", uploadRequest(unsigned)); err == nil {
		t.Fatal("an upload with another manifest's bundle was accepted")
	}
	var events []audit.AuditEvent
	if err := s.db.C("auditEvent").Find(t.Context(), nil, &events); err != nil {
		t.Fatal(err)
	}
	failures := 0
	for _, e := range events {
		if e.Action != "template_catalog.uploaded" || e.Outcome == audit.OutcomeSuccess {
			continue
		}
		failures++
		if e.Outcome != audit.OutcomeFailure {
			t.Fatalf("failure outcome: %q", e.Outcome)
		}
		if e.Actor == nil || e.Actor.Type != audit.ActorAdmin || e.Actor.ID != "operator" {
			t.Fatalf("not an operator event with the real actor: %+v", e.Actor)
		}
		if e.ResourceType != "TEMPLATE_CATALOG" || e.ResourceID != catalogRow || e.ResourceMetadata == nil || e.ResourceMetadata["source"] != "uploaded" {
			t.Fatalf("event: %+v", e)
		}
		got := map[string]string{}
		for _, c := range e.Changes {
			got[c.Field] = fmt.Sprint(c.NewValue)
		}
		if alert, _ := e.ResourceMetadata["alert"].(string); (e.ErrorMessage == "catalog_downgrade") != (alert == "catalog_downgrade") {
			t.Fatalf("alert of %s: %q", e.ErrorMessage, alert)
		}
		switch e.ErrorMessage {
		case "catalog_downgrade":
			if got["serial"] != "20261212095000" || got["digest"] != catalogDigest(downgrade.Manifest) {
				t.Fatalf("candidate marks: %+v", e.Changes)
			}
		case "catalog_invalid_upload":
			if got["serial"] != "" || got["digest"] != "" {
				t.Fatalf("an unparsed refusal carried a candidate: %+v", e.Changes)
			}
		default: // the verification refusal
			if got["serial"] != "" || got["digest"] != catalogDigest(unsigned.Manifest) {
				t.Fatalf("verification refusal %s: %+v", e.ErrorMessage, e.Changes)
			}
		}
		// Never raw bytes: the serialized event carries no uploaded content.
		blob, err := json.Marshal(e)
		if err != nil || bytes.Contains(blob, []byte("org.opencontainers")) {
			t.Fatalf("event carries raw bytes: %v", err)
		}
	}
	if failures != 3 {
		t.Fatalf("refusal events: %d, want 3", failures)
	}
	// The acceptance's own event (with its before/after marks) is there.
	uploaded := false
	for _, e := range events {
		if e.Action == "template_catalog.uploaded" && e.Outcome == audit.OutcomeSuccess {
			uploaded = true
		}
	}
	if !uploaded {
		t.Fatal("no acceptance event")
	}
	_ = db
}

// Finding 4: the stored upload proof names where the last-good CAME from,
// asserted at the CatalogStatus level (source and lastUpload), with the
// registry unreachable so the fallback path runs: upload then registry
// acceptance reports "registry"; registry then an uploaded reset reports
// "uploaded" with the RESET's actor; upload then a fetched reset reports
// "last_good" (the proof was cleared, the read just failed).
func TestPGCatalogOriginAtStatus(t *testing.T) {
	unreachable := catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
		return catalogBytes{}, catalogCode("catalog_unreachable")
	})
	t.Run("upload then registry acceptance reports registry", func(t *testing.T) {
		_, s := uploadDB(t)
		ctx := t.Context()
		if _, _, err := s.upload(ctx, "operator", uploadRequest(uploadExample(t, "20261212100000"))); err != nil {
			t.Fatal(err)
		}
		served := uploadExample(t, "20261212110000")
		r := &CatalogReader{store: s, now: time.Now, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return served, nil
		})}
		st, err := r.CatalogStatus(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if st.Source != "registry" || st.Serial != "20261212110000" || st.LastUpload != nil {
			t.Fatalf("status: %+v", st)
		}
		if state, _ := s.read(ctx); state.LastUpload != nil {
			t.Fatalf("a registry acceptance kept the upload proof: %+v", state.LastUpload)
		}
		// The registry is unreachable now: the last-good of a
		// registry-accepted catalog reports "last_good", never "uploaded".
		r.registry = unreachable
		if st, err = r.CatalogStatus(ctx, true); err != nil || st.Source != "last_good" || st.Serial != "20261212110000" || st.LastUpload != nil {
			t.Fatalf("last-good status: %+v %v", st, err)
		}
	})
	t.Run("registry then uploaded reset reports uploaded", func(t *testing.T) {
		_, s := uploadDB(t)
		ctx := t.Context()
		bad := uploadExample(t, "20261212093000")
		if _, _, err := s.acceptWithTimes(ctx, bad); err != nil {
			t.Fatal(err)
		}
		stored, err := s.read(ctx)
		if err != nil || stored.Highest.Serial != "20261212093000" {
			t.Fatalf("state: %+v %v", stored.Highest, err)
		}
		target := uploadExample(t, uploadFloor)
		r := &CatalogReader{store: s, now: time.Now, registry: unreachable}
		svc := &Service{Catalog: r}
		if _, err := svc.ResetCatalogSerial(ctx, "admin", CatalogResetRequest{
			Highest:       CatalogRecoveryMark{Serial: stored.Highest.Serial, Digest: stored.Highest.Digest},
			ConfirmSerial: stored.Highest.Serial,
			Digest:        catalogDigest(target.Manifest),
			Reason:        "restore the verified snapshot offline",
			DocumentB64:   b64(target.Document), ManifestB64: b64(target.Manifest), BundleB64: b64(target.Bundle),
		}); err != nil {
			t.Fatal(err)
		}
		// The fetched origin is gone and the reset named the uploaded target:
		// the proof is the reset itself, "uploaded" with its actor.
		st, err := r.CatalogStatus(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if st.Source != "uploaded" || st.Serial != uploadFloor {
			t.Fatalf("status: %+v", st)
		}
		if st.LastUpload == nil || st.LastUpload.Actor != "admin" {
			t.Fatalf("upload proof: %+v", st.LastUpload)
		}
	})
	t.Run("upload then fetched reset reports last_good", func(t *testing.T) {
		_, s := uploadDB(t)
		ctx := t.Context()
		if _, _, err := s.upload(ctx, "operator", uploadRequest(uploadExample(t, "20261212100000"))); err != nil {
			t.Fatal(err)
		}
		stored, err := s.read(ctx)
		if err != nil || stored.LastUpload == nil {
			t.Fatalf("state: %+v %v", stored.Highest, err)
		}
		// The fetched reset (no uploaded bytes): the registry supplies the
		// floor catalog's exact bytes back.
		floorRaw := uploadExample(t, uploadFloor)
		r := &CatalogReader{store: s, now: time.Now, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return floorRaw, nil
		})}
		svc := &Service{Catalog: r}
		if _, err := svc.ResetCatalogSerial(ctx, "admin", CatalogResetRequest{
			Highest:       CatalogRecoveryMark{Serial: stored.Highest.Serial, Digest: stored.Highest.Digest},
			ConfirmSerial: stored.Highest.Serial,
			Digest:        catalogDigest(floorRaw.Manifest),
			Reason:        "restore",
		}); err != nil {
			t.Fatal(err)
		}
		// The reset came from the registry: no proof, and with the registry
		// unreachable the last-good read reports "last_good".
		r.registry = unreachable
		st, err := r.CatalogStatus(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if st.Source != "last_good" || st.Serial != uploadFloor {
			t.Fatalf("status: %+v", st)
		}
		if st.LastUpload != nil {
			t.Fatalf("a fetched reset kept the upload proof: %+v", st.LastUpload)
		}
	})
}

func TestPGCatalogUploadManifestLayerMismatch(t *testing.T) {
	_, s := uploadDB(t)
	ctx := t.Context()
	raw := uploadExample(t, "20261212100000")
	twin := uploadExample(t, "20261212093000")
	manifest := mutate(t, raw.Manifest, func(m map[string]any) {
		l := m["layers"].([]any)[0].(map[string]any)
		l["digest"] = catalogDigest(twin.Document)
		l["size"] = float64(len(raw.Document))
	})
	if string(mutate(t, manifest, func(map[string]any) {})) == string(raw.Manifest) {
		t.Fatal("mutation did nothing")
	}
	// The mutated manifest is bound to its own bytes in the bundle (the
	// verifier's subject check would pass), so only the layer binding can
	// refuse it.
	bundle := []byte(`{"subject":"` + catalogDigest(manifest) + `"}`)
	if _, err := uploadedBytes(manifest, raw.Document, bundle); !errors.Is(err, errCatalogUpload) {
		t.Fatalf("want catalog_invalid_upload: %v", err)
	}
	q := uploadRequest(catalogBytes{Manifest: manifest, Document: raw.Document, Bundle: bundle})
	if _, _, err := s.upload(ctx, "operator", q); err == nil || !errors.Is(err, errCatalogUpload) {
		t.Fatalf("want catalog_invalid_upload: %v", err)
	}
	state, err := s.read(ctx)
	if err != nil || state.LastGood != nil || state.Highest.Serial != uploadFloor {
		t.Fatalf("a refused upload wrote state: %+v %v", state, err)
	}
}

// Finding 2: a refused uploaded serial-reset target is audited like a
// refused upload — one FAILURE template_catalog.uploaded event with the
// reset's actor, the fixed refusal code and the candidate's serial and
// digest — and the accepted reset itself stays silent (its own success event
// is template_catalog.serial_reset).
func TestPGCatalogResetRefusalAuditEvent(t *testing.T) {
	db, s := uploadDB(t)
	ctx := t.Context()
	if err := db.C("auditEvent").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	// A stored mark ABOVE the target (a reset retires the stored digest, so
	// the target must be strictly older).
	if _, _, err := s.upload(ctx, "operator", uploadRequest(uploadExample(t, "20261212110000"))); err != nil {
		t.Fatal(err)
	}
	stored, err := s.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	floor := uploadExample(t, uploadFloor)
	svc := &Service{Catalog: &CatalogReader{store: s, now: time.Now,
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			t.Fatal("the uploaded reset made a registry request")
			return catalogBytes{}, nil
		})}}
	if _, err = svc.ResetCatalogSerial(ctx, "admin", CatalogResetRequest{
		Highest: CatalogRecoveryMark{Serial: stored.Highest.Serial, Digest: stored.Highest.Digest}, ConfirmSerial: stored.Highest.Serial,
		Digest: catalogDigest(floor.Manifest), Reason: "restore the verified snapshot", DocumentB64: b64(floor.Document), ManifestB64: b64(floor.Manifest), BundleB64: b64(floor.Bundle),
	}); err != nil {
		t.Fatal(err)
	}
	// A target that verifies (the document parses) but is not older: the
	// reset refuses it catalog_invalid_recovery_target AFTER verification.
	notOlder := uploadExample(t, "20261212120000")
	_, err = svc.ResetCatalogSerial(ctx, "admin", CatalogResetRequest{
		Highest: CatalogRecoveryMark{Serial: uploadFloor, Digest: catalogDigest(floor.Manifest)}, ConfirmSerial: uploadFloor,
		Digest: catalogDigest(notOlder.Manifest), Reason: "not a reset", DocumentB64: b64(notOlder.Document), ManifestB64: b64(notOlder.Manifest), BundleB64: b64(notOlder.Bundle),
	})
	if le, ok := err.(*LifecycleError); !ok || le.Code != "catalog_invalid_recovery_target" {
		t.Fatalf("want catalog_invalid_recovery_target: %v", err)
	}
	// A target whose bundle does not verify: refused at verification, the
	// manifest digest is still recorded (never a serial).
	older := uploadExample(t, "20261212100000")
	other := uploadExample(t, "20261212080000")
	highest := CatalogRecoveryMark{Serial: uploadFloor, Digest: catalogDigest(floor.Manifest)}
	if _, err := svc.ResetCatalogSerial(ctx, "admin", CatalogResetRequest{Highest: highest, ConfirmSerial: uploadFloor,
		Digest: catalogDigest(older.Manifest), Reason: "restore with a bad bundle", DocumentB64: b64(older.Document), ManifestB64: b64(older.Manifest), BundleB64: b64(other.Bundle),
	}); err == nil {
		t.Fatal("a target with another manifest's bundle was accepted")
	}
	// A refusal before the store (the bytes do not hash to the named digest).
	if _, err := svc.ResetCatalogSerial(ctx, "admin", CatalogResetRequest{Highest: highest, ConfirmSerial: uploadFloor,
		Digest: catalogDigest(other.Manifest), Reason: "restore with a wrong digest", DocumentB64: b64(older.Document), ManifestB64: b64(older.Manifest), BundleB64: b64(older.Bundle),
	}); err == nil {
		t.Fatal("a target that does not hash to the named digest was accepted")
	}
	var events []audit.AuditEvent
	if err := s.db.C("auditEvent").Find(ctx, nil, &events); err != nil {
		t.Fatal(err)
	}
	type seen struct{ serial, digest string }
	got := map[string]seen{}
	for _, e := range events {
		if e.Action == "template_catalog.uploaded" && e.Outcome != audit.OutcomeSuccess {
			t.Fatalf("a reset refusal was recorded as an upload: %+v", e)
		}
		if e.Action != "template_catalog.serial_reset" || e.Outcome == audit.OutcomeSuccess {
			continue
		}
		if e.Actor == nil || e.Actor.ID != "admin" || e.ResourceMetadata == nil || e.ResourceMetadata["source"] != "uploaded" ||
			e.ResourceMetadata["code"] != e.ErrorMessage {
			t.Fatalf("event: %+v", e)
		}
		var v seen
		for _, c := range e.Changes {
			switch c.Field {
			case "serial":
				v.serial = fmt.Sprint(c.NewValue)
			case "digest":
				v.digest = fmt.Sprint(c.NewValue)
			}
		}
		if _, dup := got[e.ErrorMessage]; dup {
			t.Fatalf("two refusal events for %s", e.ErrorMessage)
		}
		got[e.ErrorMessage] = v
	}
	if len(got) != 3 {
		t.Fatalf("refusal events: %+v, want 3", got)
	}
	if v := got["catalog_invalid_recovery_target"]; v.serial != "20261212120000" || v.digest != catalogDigest(notOlder.Manifest) {
		t.Fatalf("after verification: %+v", v)
	}
	if v := got["catalog_digest_mismatch"]; v.serial != "" || v.digest != catalogDigest(older.Manifest) {
		t.Fatalf("before the store: %+v", v)
	}
	delete(got, "catalog_invalid_recovery_target")
	delete(got, "catalog_digest_mismatch")
	for code, v := range got { // the verification refusal
		if v.serial != "" || v.digest != catalogDigest(older.Manifest) {
			t.Fatalf("verification refusal %s: %+v", code, v)
		}
	}
	resets := 0
	for _, e := range events {
		if e.Action == "template_catalog.serial_reset" && e.Outcome == audit.OutcomeSuccess {
			resets++
		}
	}
	if resets != 1 {
		t.Fatalf("serial_reset events: %d, want 1", resets)
	}
}

// Finding 3: ONE mapping from a refusal code to its status serves the upload
// and the serial-reset routes. Every code the verifier, the policy, the
// binding and the reset itself can return is answered 400 for a malformed
// body/upload field, 409 for a policy or verification refusal of the
// candidate and 503 catalog_check_failed only when the site cannot answer —
// identically from both routes.
func TestCatalogRefusalStatusMapping(t *testing.T) {
	for code, want := range map[string]int{
		// malformed body/upload field
		"catalog_invalid_upload":   http.StatusBadRequest,
		"catalog_invalid_size":     http.StatusBadRequest,
		"catalog_invalid_manifest": http.StatusBadRequest,
		// policy or verification refusal of the candidate
		"catalog_revoked_locally": http.StatusConflict, "catalog_below_floor": http.StatusConflict,
		"catalog_serial_future": http.StatusConflict, "catalog_serial_stale": http.StatusConflict,
		"catalog_missing_signing_time": http.StatusConflict, "catalog_invalid_signing_time": http.StatusConflict,
		"catalog_pin_mismatch": http.StatusConflict, "catalog_equivocation": http.StatusConflict,
		"catalog_downgrade": http.StatusConflict, "catalog_invalid_bundle": http.StatusConflict,
		"catalog_signature_invalid": http.StatusConflict, "catalog_wrong_identity": http.StatusConflict,
		"catalog_document_mismatch": http.StatusConflict, "catalog_invalid_statement": http.StatusConflict,
		"catalog_subject_mismatch": http.StatusConflict, "catalog_source_mismatch": http.StatusConflict,
		"catalog_rerun": http.StatusConflict, "catalog_wrong_workflow": http.StatusConflict,
		"catalog_digest_mismatch": http.StatusConflict, "catalog_invalid_candidate": http.StatusConflict,
		"catalog_invalid_document": http.StatusConflict,
		// the site cannot answer
		"catalog_verifier_unavailable": http.StatusServiceUnavailable,
		"catalog_store_unavailable":    http.StatusServiceUnavailable,
		"catalog_unavailable":          http.StatusServiceUnavailable,
		"catalog_unreachable":          http.StatusServiceUnavailable,
		"catalog_check_failed":         http.StatusServiceUnavailable,
		"some driver detail":           http.StatusServiceUnavailable,
	} {
		wantCode := code
		if want == http.StatusServiceUnavailable {
			wantCode = "catalog_check_failed"
		}
		// The code decides, not the text: a wrapped refusal answers like a bare one.
		for _, err := range []error{catalogCode(code), fmt.Errorf("attempt 2: %w", catalogCode(code))} {
			if got, ok := catalogRefusalError(err).(*LifecycleError); !ok || got.Status != want || got.Code != wantCode {
				t.Errorf("%v: upload route %+v, want %d %s", err, got, want, wantCode)
			}
			if got, ok := resetError(err).(*LifecycleError); !ok || got.Status != want || got.Code != wantCode {
				t.Errorf("%v: reset route %+v, want %d %s", err, got, want, wantCode)
			}
		}
		// The same text without a code is an internal error, whatever it says.
		if got, _ := catalogRefusalError(errors.New(code)).(*LifecycleError); got.Status != http.StatusServiceUnavailable || got.Code != "catalog_check_failed" {
			t.Errorf("untyped %q: %+v", code, got)
		}
	}
	// The reset-only codes layer on top of the shared mapping.
	got, _ := resetError(fmt.Errorf("retry: %w", errCatalogChanged)).(*LifecycleError)
	if got.Status != http.StatusConflict || got.Code != "catalog_state_changed" {
		t.Errorf("state changed: %+v", got)
	}
	got, _ = resetError(catalogCode("catalog_invalid_recovery_target")).(*LifecycleError)
	if got.Status != http.StatusConflict || got.Code != "catalog_invalid_recovery_target" {
		t.Errorf("recovery target: %+v", got)
	}
}

// A refused upload or reset target that is an equivocation or a downgrade
// raises the alarm of GET catalog and keeps it across reads of the same
// catalog and across a restart (a new reader); an ordinary refusal raises
// none; only an acceptance that answers it clears it.
func TestPGCatalogRefusedCandidateAlarm(t *testing.T) {
	const current = "20261212100000"
	twinOf := func(raw catalogBytes) catalogBytes {
		raw.Manifest = mutate(t, raw.Manifest, func(m map[string]any) {
			m["layers"].([]any)[0].(map[string]any)["annotations"].(map[string]any)["org.opencontainers.image.created"] = "2026-12-12T10:07:00Z"
		})
		raw.Bundle = []byte(`{"subject":"` + catalogDigest(raw.Manifest) + `"}`)
		return raw
	}
	setup := func(t *testing.T) (catalogStore, *Service, *catalogBytes) {
		_, s := uploadDB(t)
		served := uploadExample(t, current)
		if _, _, err := s.upload(t.Context(), "operator", uploadRequest(served)); err != nil {
			t.Fatal(err)
		}
		return s, &Service{Catalog: &CatalogReader{store: s, now: time.Now}}, &served
	}
	upload := func(t *testing.T, svc *Service, raw catalogBytes) error {
		q := uploadRequest(raw)
		_, err := svc.UploadCatalog(t.Context(), "operator", CatalogUploadRequest{DocumentB64: q.DocumentB64, ManifestB64: q.ManifestB64, BundleB64: q.BundleB64})
		return err
	}
	// A new reader each time: the alarm is stored, not remembered.
	status := func(t *testing.T, s catalogStore, served *catalogBytes) CatalogStatus {
		r := &CatalogReader{store: s, now: time.Now, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			if served == nil {
				return catalogBytes{}, errCatalogUnreachable
			}
			return *served, nil
		})}
		st, err := r.CatalogStatus(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	for _, tc := range []struct {
		name, alert string
		candidate   catalogBytes
	}{
		{"downgrade", "catalog_downgrade", uploadExample(t, "20261212095000")},
		{"equivocation", "catalog_equivocation", twinOf(uploadExample(t, current))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, svc, served := setup(t)
			if le, ok := upload(t, svc, tc.candidate).(*LifecycleError); !ok || le.Code != tc.alert {
				t.Fatalf("refusal: %+v", le)
			}
			// Offline the last refresh failed for its own, ordinary reason; online the same
			// catalog is accepted again. The alarm stands in both.
			for _, reg := range []*catalogBytes{nil, served} {
				st := status(t, s, reg)
				c := st.RefusedCandidate
				if st.Alert != tc.alert || c == nil || c.Code != tc.alert || c.Actor != "operator" || c.Digest != catalogDigest(tc.candidate.Manifest) || c.Serial == "" || c.At == "" {
					t.Fatalf("status: alert %q candidate %+v", st.Alert, c)
				}
				if st.Serial != current || (reg == nil) != (st.Refusal == "catalog_unreachable") {
					t.Fatalf("the alarm changed the rest of the status: %+v", st)
				}
			}
			next := uploadExample(t, "20261212120000")
			if st := status(t, s, &next); st.Alert != "" || st.RefusedCandidate != nil {
				t.Fatalf("a newer catalog left the alarm: %+v", st.RefusedCandidate)
			}
		})
	}
	t.Run("an accepted upload clears it", func(t *testing.T) {
		s, svc, served := setup(t)
		_ = upload(t, svc, uploadExample(t, "20261212095000"))
		if st := status(t, s, nil); st.Alert == "" {
			t.Fatal("no alarm to clear")
		}
		if err := upload(t, svc, *served); err != nil {
			t.Fatal(err)
		}
		if st := status(t, s, nil); st.Alert != "" || st.RefusedCandidate != nil {
			t.Fatalf("alarm after the current catalog was uploaded again: %+v", st)
		}
	})
	t.Run("a reset raises it and clears it", func(t *testing.T) {
		s, svc, served := setup(t)
		reset := func(raw catalogBytes) error {
			_, err := svc.ResetCatalogSerial(t.Context(), "admin", CatalogResetRequest{
				Highest: CatalogRecoveryMark{Serial: current, Digest: catalogDigest(served.Manifest)}, ConfirmSerial: current,
				Digest: catalogDigest(raw.Manifest), Reason: "restore", DocumentB64: b64(raw.Document), ManifestB64: b64(raw.Manifest), BundleB64: b64(raw.Bundle)})
			return err
		}
		if err := reset(twinOf(uploadExample(t, current))); err == nil {
			t.Fatal("a twin of the stored serial was accepted")
		}
		if st := status(t, s, nil); st.Alert != "catalog_equivocation" || st.RefusedCandidate == nil || st.RefusedCandidate.Actor != "admin" {
			t.Fatalf("status: %+v", st)
		}
		if err := reset(uploadExample(t, uploadFloor)); err != nil {
			t.Fatal(err)
		}
		if st := status(t, s, nil); st.Alert != "" || st.RefusedCandidate != nil {
			t.Fatalf("alarm after the reset: %+v", st)
		}
	})
	t.Run("an ordinary refusal raises none", func(t *testing.T) {
		s, svc, _ := setup(t)
		unsigned := uploadExample(t, "20261212110000")
		unsigned.Bundle = []byte(`{"subject":"x"}`)
		for _, raw := range []catalogBytes{unsigned, uploadExample(t, "20261211090000")} {
			if err := upload(t, svc, raw); err == nil {
				t.Fatal("accepted")
			}
		}
		if st := status(t, s, nil); st.Alert != "" || st.RefusedCandidate != nil {
			t.Fatalf("status: %+v", st)
		}
	})
}

// An error without a code (a driver detail) reaches neither the status nor
// the audit.
func TestPGCatalogStatusHidesInternalErrors(t *testing.T) {
	_, s := uploadDB(t)
	var audited []CatalogStatus
	r := &CatalogReader{store: s, now: time.Now, audit: func(st CatalogStatus) { audited = append(audited, st) },
		registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) {
			return catalogBytes{}, errors.New("dial tcp: driver detail")
		})}
	st, err := r.CatalogStatus(t.Context(), true)
	if err != nil || st.Refusal != "catalog_check_failed" || len(audited) != 1 || audited[0].Refusal != "catalog_check_failed" {
		t.Fatalf("status %+v audited %+v: %v", st, audited, err)
	}
}

type failingCatalogVerifier struct{ err error }

func (v failingCatalogVerifier) verifyCatalog(context.Context, catalogBytes) (*catalogDocument, catalogSigningTimes, error) {
	return nil, catalogSigningTimes{}, v.err
}

// The code shown leaves the cause out, so the API log must have it: for a
// stored catalog that fails after a good refresh (no refresh to log it) and for
// the answer of an upload.
func TestPGCatalogRefusalCauseIsLogged(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{errors.New("verifier detail"), "catalog_check_failed"},
		{fmt.Errorf("%w: verifier detail", catalogCode("catalog_invalid_document")), "catalog_invalid_document"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			_, s := uploadDB(t)
			raw := uploadExample(t, "20261212100000")
			r := &CatalogReader{store: s, now: time.Now, registry: catalogSourceFunc(func(context.Context, string) (catalogBytes, error) { return raw, nil })}
			if st, err := r.CatalogStatus(t.Context(), true); err != nil || st.Refusal != "" {
				t.Fatalf("refresh: %+v %v", st, err)
			}
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(prev)
			logged := func(where string) {
				t.Helper()
				if got := logs.String(); strings.Count(got, "verifier detail") != 1 || !strings.Contains(got, "code="+tc.code) {
					t.Fatalf("%s: log %q", where, got)
				}
				logs.Reset()
			}
			r.store.verifier = failingCatalogVerifier{tc.err}
			st, err := r.CatalogStatus(t.Context(), false)
			if err != nil || st.Refusal != tc.code || st.Source != "builtin" {
				t.Fatalf("cached status: %+v %v", st, err)
			}
			logged("cached status")
			q := uploadRequest(raw)
			_, err = (&Service{Catalog: r}).UploadCatalog(t.Context(), "operator", CatalogUploadRequest{DocumentB64: q.DocumentB64, ManifestB64: q.ManifestB64, BundleB64: q.BundleB64})
			if le, ok := err.(*LifecycleError); !ok || le.Code != tc.code || strings.Contains(le.Error(), "detail") {
				t.Fatalf("upload: %v", err)
			}
			logged("upload")
		})
	}
}

// ── the token realm of a mirror ────────────────────────────────────────────

// A mirror without a usable /token whose reads answer 401 names its token
// endpoint in WWW-Authenticate. The token is asked there, on the mirror's own
// host only, for our own scope only, and without any credential.
func TestCatalogMirrorTokenRealm(t *testing.T) {
	const host = "mirror.internal:5000"
	raw := uploadExample(t, uploadFloor)
	bundleManifest, err := json.Marshal(Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest, Config: &Descriptor{MediaType: catalogBundleType}, Layers: []Descriptor{layer("bundle.json", catalogBundleLayerType, raw.Bundle)}})
	if err != nil {
		t.Fatal(err)
	}
	base := "/v2/" + catalogRepository
	blobs := map[string][]byte{
		base + "/manifests/v1": raw.Manifest, base + "/manifests/" + catalogDigest(raw.Manifest): raw.Manifest, base + "/blobs/" + catalogDigest(raw.Document): raw.Document,
		base + "/manifests/v1-" + uploadFloor + "-bundle": bundleManifest, base + "/manifests/" + catalogDigest(bundleManifest): bundleManifest, base + "/blobs/" + catalogDigest(raw.Bundle): raw.Bundle,
	}
	const ours = `Bearer realm="https://mirror.internal:5000/service/token?account=x",service="harbor-registry",scope="repository:other/secret:pull,push"`
	notFound := func(req *http.Request) *http.Response { return catalogReply(req, nil, 404) }
	for _, tc := range []struct {
		name       string
		challenges []string
		fixed      func(*http.Request) *http.Response // the answer of /token
		reply      string                             // the answer of the realm
		want       string                             // "" = the catalog is read
	}{
		{"no fixed endpoint", []string{ours}, notFound, `{"token":"realm-example"}`, ""},
		{"a web page at the fixed endpoint", []string{ours}, func(req *http.Request) *http.Response {
			return catalogReply(req, []byte("<!doctype html>"), 200)
		}, `{"token":"realm-example"}`, ""},
		{"access_token, after a Basic challenge", []string{`Basic realm="x"`, ours}, notFound, `{"access_token":"realm-example"}`, ""},
		{"no token in the answer", []string{ours}, notFound, `{}`, "catalog_invalid_token_response"},
		{"only Basic", []string{`Basic realm="https://mirror.internal:5000/service/token"`}, notFound, "", "catalog_unreachable"},
		{"another host", []string{`Bearer realm="https://metadata.example/latest"`}, notFound, "", "catalog_token_realm_refused"},
		{"another port", []string{`Bearer realm="https://mirror.internal/service/token"`}, notFound, "", "catalog_token_realm_refused"},
		{"plain http", []string{`Bearer realm="http://mirror.internal:5000/service/token"`}, notFound, "", "catalog_token_realm_refused"},
		{"userinfo", []string{`Bearer realm="https://mirror.internal:5000@other.example/token"`}, notFound, "", "catalog_token_realm_refused"},
		{"credentials", []string{`Bearer realm="https://u:p@mirror.internal:5000/token"`}, notFound, "", "catalog_token_realm_refused"},
		{"relative", []string{`Bearer realm="/service/token"`}, notFound, "", "catalog_token_realm_refused"},
		{"no realm", []string{`Bearer service="x"`}, notFound, "", "catalog_token_realm_refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realm := 0
			reg := catalogRegistry{host: host, transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Scheme != "https" || req.URL.Host != host || req.URL.User != nil {
					t.Fatalf("request left the mirror: %s", req.URL)
				}
				auth := req.Header.Get("Authorization")
				switch req.URL.Path {
				case "/token":
					return tc.fixed(req), nil
				case "/service/token":
					realm++
					q := req.URL.Query()
					if auth != "" || q.Get("account") != "x" || q.Get("service") != "harbor-registry" || len(q["scope"]) != 1 || q.Get("scope") != "repository:"+catalogRepository+":pull" {
						t.Fatalf("token request: %q %v", auth, q)
					}
					return catalogReply(req, []byte(tc.reply), 200), nil
				}
				if auth != "Bearer realm-example" {
					res := catalogReply(req, nil, 401)
					res.Header["Www-Authenticate"] = tc.challenges
					return res, nil
				}
				b, ok := blobs[req.URL.Path]
				if !ok {
					t.Fatalf("unexpected path %s", req.URL.Path)
				}
				return catalogReply(req, b, 200), nil
			})}
			got, err := reg.fetch(t.Context(), "v1")
			if tc.want != "" {
				if err == nil || catalogRefusal(err) != tc.want {
					t.Fatalf("want %s: %v", tc.want, err)
				}
				return
			}
			if err != nil || realm != 1 || !bytes.Equal(got.Manifest, raw.Manifest) || !bytes.Equal(got.Document, raw.Document) || !bytes.Equal(got.Bundle, raw.Bundle) {
				t.Fatalf("realm requests %d: %v", realm, err)
			}
		})
	}
	// The default port may be written out on either side.
	if p, err := (catalogRegistry{host: "mirror.internal"}).realmPath(`Bearer realm="https://Mirror.internal:443/t"`); err != nil || !strings.HasPrefix(p, "/t?") {
		t.Errorf("default port: %q %v", p, err)
	}
	// ghcr.io answers its own /token: garbage there stays a refusal, never a second try.
	calls := 0
	ghcr := catalogRegistry{transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return catalogReply(req, []byte("<html>"), 200), nil
	})}
	if _, err := ghcr.fetch(t.Context(), "v1"); catalogRefusal(err) != "catalog_invalid_token_response" || calls != 1 {
		t.Errorf("ghcr.io with a bad token answer: %v after %d calls", err, calls)
	}
}

// A header of blanks is no challenge (it used to index an empty slice).
func TestParseChallengeBlank(t *testing.T) {
	for _, h := range []string{"", " ", "   ", "Bearer", " Bearer "} {
		if got := parseChallenge(h); len(got) != 0 {
			t.Errorf("%q: %v", h, got)
		}
	}
	if got := parseChallenge(` bearer realm="https://a/b",service="s"`); got["realm"] != "https://a/b" || got["service"] != "s" {
		t.Errorf("params: %v", got)
	}
}
