package platformlife

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

func certList(status map[string]any) map[string]any {
	return map[string]any{"items": []any{map[string]any{
		"metadata": map[string]any{"name": "s3-gateway", "namespace": "platform-edge"},
		"status":   status,
	}}}
}

func storeGatewayCert(t *testing.T, in *Installation, now time.Time, names ...string) *OperatorCertificate {
	t.Helper()
	is := newTestIssuer(t)
	if len(names) == 0 {
		names = []string{in.Spec.ObjectStore.Host}
	}
	chain, key := is.issue(t, names, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	c, err := SealCertificate(testCertKeys(t), in.ID, CertStore, in.Spec.ObjectStore.Host, chain, key, now)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The certificate source validation: default empty mode is internal; bad email; acme-http refused with its sentence;
// upload without a stored certificate; wrong-host upload certificate; acme without a sealed token; internal with an
// email refused; and the accepted cases.
func TestObjectStoreTLSProblems(t *testing.T) {
	now := time.Now()
	in := storeRunInstallation(t)
	sec := &Secrets{}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 0 {
		t.Fatalf("absent tls: %v", got)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSInternal, ACMEEmail: "ops@example.org"}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "acmeEmail") {
		t.Fatalf("internal email: %v", got)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: "acme-http"}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "port 80") || !strings.Contains(got[0], "DNS-01") {
		t.Fatalf("acme-http: %v", got)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: "lets-encrypt"}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "must be") {
		t.Fatalf("unknown mode: %v", got)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSACMEDnsCF}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "acmeEmail") {
		t.Fatalf("acme no email: %v", got)
	}
	in.Spec.ObjectStore.TLS.ACMEEmail = "not-an-email"
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "acmeEmail") {
		t.Fatalf("acme bad email: %v", got)
	}
	in.Spec.ObjectStore.TLS.ACMEEmail = "ops@example.org"
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "Cloudflare API token") {
		t.Fatalf("acme no token: %v", got)
	}
	sec.StoreACME = &StoreACME{Provider: "cloudflare", CloudflareToken: "cf-token-0123456789abcdef"}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 0 {
		t.Fatalf("acme ok: %v", got)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSUpload}
	if got := in.ObjectStoreTLSProblems(sec, now); len(got) != 1 || !strings.Contains(got[0], "no certificate of yours is stored") {
		t.Fatalf("upload no cert: %v", got)
	}
	is := newTestIssuer(t)
	wc, wk := is.issue(t, []string{"s3.other.invalid"}, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	wrong, err := SealCertificate(testCertKeys(t), in.ID, CertStore, "s3.other.invalid", wc, wk, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := in.ObjectStoreTLSProblems(&Secrets{Certificates: map[string]*OperatorCertificate{CertStore: wrong}}, now); len(got) != 1 || !strings.Contains(got[0], "cannot serve the gateway") || !strings.Contains(got[0], "does not name s3.example.invalid") {
		t.Fatalf("upload wrong host: %q", got)
	}
	good := storeGatewayCert(t, in, now)
	if got := in.ObjectStoreTLSProblems(&Secrets{Certificates: map[string]*OperatorCertificate{CertStore: good}}, now); len(got) != 0 {
		t.Fatalf("upload ok: %v", got)
	}
	if got := in.ObjectStoreTLSProblems(&Secrets{Certificates: map[string]*OperatorCertificate{CertStore: good}}, now.AddDate(2, 0, 0)); len(got) != 1 || !strings.Contains(got[0], "expired on") {
		t.Fatalf("upload expired: %v", got)
	}
	// A wildcard certificate for the site also names the exact host.
	wild := storeGatewayCert(t, in, now, "*.example.invalid")
	if got := in.ObjectStoreTLSProblems(&Secrets{Certificates: map[string]*OperatorCertificate{CertStore: wild}}, now); len(got) != 0 {
		t.Fatalf("upload wildcard: %v", got)
	}
	in.Spec.ObjectStore.Enabled = false
	if got := in.ObjectStoreTLSProblems(sec, now); got != nil {
		t.Fatalf("disabled: %v", got)
	}
}

// The stored certificate use for the gateway checks the exact s3.<site> host: a wildcard parent covers it, another
// host does not, and a sealed gateway certificate opens only for its installation and use.
func TestStoreCertificateExactHost(t *testing.T) {
	now := time.Now()
	in := storeRunInstallation(t)
	c := storeGatewayCert(t, in, now)
	if c.DNSNames[0] != "s3.example.invalid" {
		t.Fatalf("DNS names %v", c.DNSNames)
	}
	if _, _, err := c.Open(testCertKeys(t), in.ID, CertStore); err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, _, err := c.Open(testCertKeys(t), in.ID, CertSandbox); err == nil {
		t.Fatal("gateway certificate opened as the sandbox use")
	}
	is := newTestIssuer(t)
	other, otherKey := is.issue(t, []string{"s3.other.invalid"}, now.Add(-time.Hour), now.AddDate(1, 0, 0), false)
	if _, refused := SealCertificate(testCertKeys(t), in.ID, CertStore, in.Spec.ObjectStore.Host, other, otherKey, now); refused == nil ||
		!strings.Contains(refused.Error(), "does not name s3.example.invalid") {
		t.Fatalf("wrong host sealed: %v", refused)
	}
	// CertificateDomain names the store host only while the store is enabled.
	if d, ok := in.CertificateDomain(CertStore); !ok || d != "s3.example.invalid" {
		t.Fatalf("domain %q %v", d, ok)
	}
	off := storeRunInstallation(t)
	off.Spec.ObjectStore.Enabled = false
	if _, ok := off.CertificateDomain(CertStore); ok {
		t.Fatal("disabled store names a domain")
	}
}

// Validate refuses a bad tls block (pure: no stored cert or token is read).
func TestValidateObjectStoreTLS(t *testing.T) {
	for name, tls := range map[string]*StoreTLS{
		"bogus":     {Mode: "bogus"},
		"acme-http": {Mode: "acme-http"},
		"email":     {Mode: StoreTLSInternal, ACMEEmail: "a@b.example"},
		"no email":  {Mode: StoreTLSACMEDnsCF},
	} {
		in := validInstallation(t)
		in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true, Host: "s3.example.invalid", TLS: tls}
		if err := in.Validate(); err == nil || !strings.Contains(err.Error(), "spec.objectStore.tls") {
			t.Errorf("%s: %v", name, err)
		}
	}
	in := validInstallation(t)
	in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true, Host: "s3.example.invalid", TLS: &StoreTLS{Mode: StoreTLSACMEDnsCF, ACMEEmail: "ops@example.org"}}
	if err := in.Validate(); err != nil && strings.Contains(err.Error(), "spec.objectStore.tls") {
		t.Errorf("valid acme: %v", err)
	}
}

// Only the tls sub-object may change on an enabled store block; every other diff stays ErrObjectStorePreserved.
func TestObjectStorePreserveAllowsOnlyTLSChange(t *testing.T) {
	stored := &ObjectStoreSpec{Enabled: true, TenantSizeGiB: 100, InternalCapacityGiB: 50, Host: "s3.example.invalid", GatewayIP: "10.200.200.205", PathStyle: true}
	next := &Spec{ObjectStore: stored.clone()}
	next.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSACMEDnsCF, ACMEEmail: "ops@example.org"}
	if err := next.PreserveObjectStore(&Spec{ObjectStore: stored}, false); err != nil {
		t.Fatalf("tls-only change refused: %v", err)
	}
	if next.ObjectStore.TLS == nil || next.ObjectStore.TLS.Mode != StoreTLSACMEDnsCF {
		t.Fatal("tls change not kept")
	}
	for name, edit := range map[string]func(*ObjectStoreSpec){
		"size":    func(s *ObjectStoreSpec) { s.TenantSizeGiB = 101 },
		"host":    func(s *ObjectStoreSpec) { s.Host = "s3.other.invalid" },
		"address": func(s *ObjectStoreSpec) { s.GatewayIP = "10.200.200.206" },
		"tls ref": func(s *ObjectStoreSpec) { s.TLSSecretRef = "other" },
		"profile": func(s *ObjectStoreSpec) { s.StorageProfile = "other" },
		"admin":   func(s *ObjectStoreSpec) { s.AdminSources = []string{"10.0.0.0/24"} },
	} {
		req := &Spec{ObjectStore: stored.clone()}
		req.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSUpload}
		edit(req.ObjectStore)
		if err := req.PreserveObjectStore(&Spec{ObjectStore: stored}, false); !errors.Is(err, ErrObjectStorePreserved) {
			t.Errorf("%s: %v", name, err)
		}
	}
	req := &Spec{ObjectStore: stored.clone()}
	req.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSInternal}
	if err := req.PreserveObjectStore(&Spec{ObjectStore: stored}, false); err != nil {
		t.Fatalf("internal tls: %v", err)
	}
}

// The values sent to the chart per mode; an empty tlsSecretRef uses the fixed gateway Secret name.
func TestGatewayChartValuesTLSModes(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := storeRenderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	for mode, want := range map[string]map[string]any{
		"":                {"mode": "internal"},
		StoreTLSInternal:  {"mode": "internal"},
		StoreTLSUpload:    {"mode": "upload"},
		StoreTLSACMEDnsCF: {"mode": "acme-dns-cloudflare", "acmeEmail": "ops@example.org"},
	} {
		s := in.Spec.ObjectStore.clone()
		if mode == StoreTLSACMEDnsCF {
			s.TLS = &StoreTLS{Mode: mode, ACMEEmail: "ops@example.org"}
		} else if mode != "" {
			s.TLS = &StoreTLS{Mode: mode}
		}
		ri2 := ri
		ri2.ObjectStore = s
		v, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri2)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		got := v["tls"].(map[string]any)
		if len(got) != len(want) || got["mode"] != want["mode"] || got["acmeEmail"] != want["acmeEmail"] {
			t.Errorf("%s: tls %v, want %v", mode, got, want)
		}
	}
	s := in.Spec.ObjectStore.clone()
	s.TLSSecretRef = ""
	ri2 := ri
	ri2.ObjectStore = s
	v, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri2)
	if err != nil || v["tlsSecretName"] != StoreTLSSecretDefault {
		t.Fatalf("fixed TLS Secret name: %v %v", v, err)
	}
}

func tlsTestClient(t *testing.T, seed *fakeSeed) *kamajik8s.Client {
	t.Helper()
	kc, err := kamajik8s.BuildKubeconfig("wl", seed.url, []byte(seed.caPEM()), wlAdmin)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := kamajik8s.New(kc)
	if err != nil {
		t.Fatal(err)
	}
	return wl
}

// The Check rows: internal Ready/NotReady/read failure + CA sum; upload ok/expiring/expired/missing; acme solver
// failure text verbatim and ok; every read failure warns, never fails.
func TestStoreTLSCheckRows(t *testing.T) {
	b := storeRunFixture(t)
	in := storeRunInstallation(t)
	seed := newFakeSeed(t, staticCA(t), func() string { return "" })
	seed.sa = wlAdmin
	wl := tlsTestClient(t, seed)
	now := time.Now()
	certPath := "/apis/cert-manager.io/v1/namespaces/platform-edge/certificates"
	pf := Preflight{Installation: in, Workload: wl}
	rows := checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckWarn || !strings.Contains(c.Message, "not on the cluster") {
		t.Fatalf("internal before the Certificate exists: %+v", c)
	}
	bad := newFakeSeed(t, staticCA(t), func() string { return "" })
	bad.sa = wlAdmin
	bad.deny = append(bad.deny, denial{status: 500, message: "boom"})
	pfBad := Preflight{Installation: in, Workload: tlsTestClient(t, bad)}
	if c := checkMap(pfBad.storeTLSCheckRows(t.Context(), b, in))["object-store-tls"]; c.Status != CheckWarn || !strings.Contains(c.Message, "Could not read") {
		t.Fatalf("internal read failure: %+v", c)
	}
	seed.put(certPath, certList(map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "notAfter": now.AddDate(0, 6, 0).Format(time.RFC3339)}))
	seed.put("/api/v1/namespaces/platform-edge/secrets/s3-ca", map[string]any{"data": map[string]any{
		"tls.crt": b64("-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n")}})
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckOK || !strings.Contains(c.Message, "sha256") || !strings.Contains(c.Message, "must trust it") {
		t.Fatalf("internal ok: %+v", c)
	}
	seed.put(certPath, certList(map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "Issuing", "message": "waiting for ACME order"}}}))
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckWarn || !strings.Contains(c.Message, "Issuing: waiting for ACME order") {
		t.Fatalf("internal not ready: %+v", c)
	}
	seed.put(certPath, certList(map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "notAfter": now.AddDate(0, 2, 0).Format(time.RFC3339)}))
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSUpload}
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckWarn || !strings.Contains(c.Message, "No gateway certificate") {
		t.Fatalf("upload no cert: %+v", c)
	}
	cert := storeGatewayCert(t, in, now)
	pf.Certificates = map[string]*OperatorCertificate{CertStore: cert}
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckOK || !strings.Contains(c.Message, "valid until") {
		t.Fatalf("upload ok: %+v", c)
	}
	soon := *cert
	soon.NotAfter = now.Add(10 * 24 * time.Hour)
	pf.Certificates = map[string]*OperatorCertificate{CertStore: &soon}
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckWarn || !strings.Contains(c.Message, "expires on") {
		t.Fatalf("upload expiring: %+v", c)
	}
	past := *cert
	past.NotAfter = now.Add(-time.Hour)
	pf.Certificates = map[string]*OperatorCertificate{CertStore: &past}
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls"]; c.Status != CheckWarn || !strings.Contains(c.Message, "expired on") {
		t.Fatalf("upload expired: %+v", c)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSACMEDnsCF, ACMEEmail: "ops@example.org"}
	seed.put(certPath, certList(map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "Failed", "message": "ACME 403: CF token lacks DNS:Edit"}}}))
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls-acme"]; c.Status != CheckWarn || !strings.Contains(c.Message, "ACME 403: CF token lacks DNS:Edit") || !strings.Contains(c.Message, "kubectl describe challenge") {
		t.Fatalf("acme solver failure: %+v", c)
	}
	seed.put(certPath, certList(map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "notAfter": now.AddDate(0, 2, 0).Format(time.RFC3339)}))
	rows = checkMap(pf.storeTLSCheckRows(t.Context(), b, in))
	if c := rows["object-store-tls-acme"]; c.Status != CheckOK || !strings.Contains(c.Message, "succeeded") {
		t.Fatalf("acme ok: %+v", c)
	}
}

func decodeB64(v string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(v)
	return string(raw), err
}

// Run: upload writes the operator's stored certificate as the gateway's TLS Secret; internal records the CA; acme
// writes the solver token before the sync; leaving acme deletes the solver Secret.
func TestStoreTLSRunWrites(t *testing.T) {
	now := time.Now()
	runStage := func(t *testing.T, tls *StoreTLS, cert *OperatorCertificate, token string) (*platform, *Installation, *Secrets) {
		t.Helper()
		overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
		p := newPlatform(t, RunApply)
		p.r.CertificateKeys = testCertKeys(t)
		p.r.EnsureBucket = func(context.Context, client.ObjectStoreConfig, string) error {
			return nil
		}
		p.mutate(func(r *Run, in *Installation, sec *Secrets) {
			in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
			in.Spec.ObjectStore.TLS = tls
			r.BOM.SHA256 = "store-bom"
			r.ID, in.LastRunID = "pr-0123456789abcdef", "pr-0123456789abcdef"
			if cert != nil {
				if sec.Certificates == nil {
					sec.Certificates = map[string]*OperatorCertificate{}
				}
				sec.Certificates[CertStore] = cert
			}
			if token != "" {
				sec.StoreACME = &StoreACME{Provider: "cloudflare", CloudflareToken: token}
			}
		})
		p.upTo(stageWorkloadPlatform)
		// A fresh cluster, as TestStoreRunStages: the CiliumNetworkPolicy CRD and the std StorageClass exist only once
		// Cilium's and proxmox-csi's Application synced, and the gateway's Application is Healthy only while its TLS
		// Secret is on the cluster (the Deployment mounts it): in upload mode that Secret must be written before the
		// gateway's wave, not by the post-sync rewrite.
		mode := ""
		if tls != nil {
			mode = tls.Mode
		}
		p.seed.argo = func(app map[string]any) map[string]map[string]any {
			switch str(app, "spec", "source", "chart") {
			case "cilium":
				p.wl.put("/apis/apiextensions.k8s.io/v1/customresourcedefinitions/ciliumnetworkpolicies.cilium.io", map[string]any{
					"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "ciliumnetworkpolicies.cilium.io"}})
			case "proxmox-csi-plugin":
				p.wl.put("/apis/storage.k8s.io/v1/storageclasses/std", map[string]any{
					"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
					"metadata":    map[string]any{"name": "std", "uid": "33333333-3333-4333-8333-333333333333", "resourceVersion": "rv-1"},
					"provisioner": csiDriver, "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete", "allowVolumeExpansion": true,
					"parameters": map[string]any{"storage": "local-lvm", "csi.storage.k8s.io/fstype": "ext4"}})
			case servicesGatewayChart:
				switch {
				case mode == StoreTLSUpload:
					if p.wl.obj("/api/v1/namespaces/platform-edge/secrets/edge.tls") == nil {
						app["status"].(map[string]any)["health"] = map[string]any{"status": "Progressing"}
					}
				default: // cert-manager issues the serving Certificate's Secret
					p.wl.put("/api/v1/namespaces/platform-edge/secrets/edge.tls", map[string]any{"type": "kubernetes.io/tls", "data": map[string]any{
						"tls.crt": b64("-----BEGIN CERTIFICATE-----\nGATEWAY\n-----END CERTIFICATE-----\n"), "tls.key": b64("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n")}})
				}
			}
			return nil
		}
		for _, path := range []string{"/api/v1/namespaces/store-green/persistentvolumeclaims", "/api/v1/namespaces/store-blue/persistentvolumeclaims", "/api/v1/persistentvolumes"} {
			kind := "PersistentVolumeClaimList"
			if strings.HasSuffix(path, "persistentvolumes") {
				kind = "PersistentVolumeList"
			}
			p.wl.put(path, map[string]any{"apiVersion": "v1", "kind": kind, "metadata": map[string]any{"resourceVersion": "rv-1"}, "items": []any{}})
		}
		p.wl.put("/apis/cert-manager.io/v1/namespaces/platform-edge/certificates/s3-gateway", map[string]any{
			"apiVersion": "cert-manager.io/v1", "kind": "Certificate", "metadata": map[string]any{"name": "s3-gateway", "namespace": "platform-edge"},
			"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "notAfter": now.AddDate(0, 6, 0).Format(time.RFC3339)}})
		p.wl.put("/api/v1/namespaces/platform-edge/secrets/s3-ca", map[string]any{"data": map[string]any{
			"tls.crt": b64("-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n")}})
		end := ""
		for range 30 {
			end = p.once()
			if !strings.HasPrefix(end, "defer:") {
				break
			}
		}
		if end != "complete" {
			t.Fatalf("store apply: %s: %+v", end, p.stage(stageWorkloadPlatform))
		}
		_, in, sec := p.state.snapshot()
		return p, in, sec
	}

	t.Run("internal records the CA", func(t *testing.T) {
		_, in, _ := runStage(t, &StoreTLS{Mode: StoreTLSInternal}, nil, "")
		st := in.Status.ObjectStore
		if st == nil || st.TLSMode != StoreTLSInternal || st.TLSCA == "" || !strings.Contains(st.TLSCA, "BEGIN CERTIFICATE") {
			t.Fatalf("status %+v", st)
		}
		if st.TLSCASum != portalCASum(st.TLSCA) {
			t.Fatal("CA sum not the sha256 of the PEM")
		}
	})
	t.Run("upload writes the operator certificate", func(t *testing.T) {
		in0 := storeRunInstallation(t)
		cert := storeGatewayCert(t, in0, now)
		p, in, sec := runStage(t, &StoreTLS{Mode: StoreTLSUpload}, cert, "")
		s := p.wl.obj("/api/v1/namespaces/platform-edge/secrets/edge.tls")
		if s == nil || str(s, "type") != "kubernetes.io/tls" {
			t.Fatalf("TLS Secret missing: %v", s)
		}
		crt, _ := decodeB64(str(s, "data", "tls.crt"))
		key, _ := decodeB64(str(s, "data", "tls.key"))
		if !strings.Contains(crt, "BEGIN CERTIFICATE") || !strings.Contains(key, "PRIVATE KEY") {
			t.Fatal("TLS Secret does not hold the certificate and key")
		}
		p.leaks(t, key)
		if in.Status.ObjectStore == nil || in.Status.ObjectStore.TLSMode != StoreTLSUpload || in.Status.ObjectStore.TLSCA != "" {
			t.Fatalf("status after upload: %+v", in.Status.ObjectStore)
		}
		if sec.Certificates[CertStore] == nil {
			t.Fatal("upload certificate lost from secrets")
		}
	})
	t.Run("acme writes the solver token", func(t *testing.T) {
		const tok = "cf-token-0123456789abcdef0123456789abcdef"
		p, in, _ := runStage(t, &StoreTLS{Mode: StoreTLSACMEDnsCF, ACMEEmail: "ops@example.org"}, nil, tok)
		s := p.wl.obj("/api/v1/namespaces/platform-edge/secrets/s3-acme-cloudflare")
		if s == nil {
			t.Fatalf("solver token Secret missing")
		}
		got, _ := decodeB64(str(s, "data", "api-token"))
		if got != tok {
			t.Fatal("solver Secret does not hold the token")
		}
		p.leaks(t, tok)
		if in.Status.ObjectStore == nil || in.Status.ObjectStore.TLSMode != StoreTLSACMEDnsCF {
			t.Fatalf("status after acme: %+v", in.Status.ObjectStore)
		}
	})
}

// Leaving acme deletes the solver token Secret (storeTLSPreSync); upload rewrites the gateway's TLS Secret on every
// apply after the sync, even one that was cert-manager's Opaque Secret (storeTLSPostSync is unconditional in upload).
func TestStoreTLSLeavingAcmeAndUploadRewrite(t *testing.T) {
	now := time.Now()
	overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
	p := newPlatform(t, RunApply)
	p.r.CertificateKeys = testCertKeys(t)
	in0 := storeRunInstallation(t)
	cert := storeGatewayCert(t, in0, now)
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Spec.ObjectStore = in0.Spec.ObjectStore
		in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSUpload}
		if sec.Certificates == nil {
			sec.Certificates = map[string]*OperatorCertificate{}
		}
		sec.Certificates[CertStore] = cert
	})
	run, in, sec := p.state.snapshot()
	x := &acq{run: run, in: in, sec: sec, r: p.r, j: p.job, runID: run.ID, lost: func() bool { return false }}
	seed := p.wl
	seed.put("/api/v1/namespaces/platform-edge/secrets/s3-acme-cloudflare", map[string]any{"data": map[string]any{"api-token": b64("cf-token-0123456789abcdef")}})
	seed.put("/api/v1/namespaces/platform-edge/secrets/edge.tls", map[string]any{"type": "Opaque", "data": map[string]any{"tls.crt": b64("old"), "tls.key": b64("old")}})
	wl := tlsTestClient(t, seed)
	x.bom = storeRunFixture(t)
	if err := x.storeTLSPreSync(context.Background(), wl); err != nil {
		t.Fatal(err)
	}
	if seed.obj("/api/v1/namespaces/platform-edge/secrets/s3-acme-cloudflare") != nil {
		t.Fatal("solver token Secret not deleted on leaving acme")
	}
	if err := x.storeTLSPostSync(context.Background(), wl); err != nil {
		t.Fatal(err)
	}
	got := seed.obj("/api/v1/namespaces/platform-edge/secrets/edge.tls")
	if got == nil || str(got, "type") != "kubernetes.io/tls" {
		t.Fatalf("TLS Secret not rewritten: %v", got)
	}
	crt, _ := decodeB64(str(got, "data", "tls.crt"))
	if !strings.Contains(crt, "BEGIN CERTIFICATE") {
		t.Fatal("TLS Secret not rewritten from the stored certificate")
	}
}

// The plan row object-store-tls shows the mode change and the CA sum, and none when settings agree.
func TestStoreTLSPlanRow(t *testing.T) {
	in := storeRunInstallation(t)
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSACMEDnsCF, ACMEEmail: "ops@example.org"}
	in.Status.ObjectStore = &ObjectStoreStatus{TLSMode: StoreTLSInternal, TLSCASum: "abcdef0123456789"}
	rows := in.storeTLSChanges()
	if len(rows) != 1 || rows[0].Name != "object-store-tls" || rows[0].From != "internal" || rows[0].To != "acme-dns-cloudflare" || !strings.Contains(rows[0].Impact, "abcdef012345") {
		t.Fatalf("mode change row: %+v", rows)
	}
	in.Status.ObjectStore.TLSMode = StoreTLSACMEDnsCF
	in.Status.ObjectStore.TLSCASum = ""
	if rows := in.storeTLSChanges(); len(rows) != 0 {
		t.Fatalf("agreed settings: %+v", rows)
	}
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSInternal}
	in.Status.ObjectStore = &ObjectStoreStatus{TLSMode: StoreTLSInternal}
	if rows := in.storeTLSChanges(); len(rows) != 1 || rows[0].To != "internal CA" {
		t.Fatalf("missing CA row: %+v", rows)
	}
}

// The portal's admin path and the rustfs row trust the operator's caCert when set, else in internal mode the CA a
// run recorded: without it the register stage cannot verify a gateway the platform certified itself.
func TestStoreTrustBundle(t *testing.T) {
	in := &Installation{}
	in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true}
	if got := in.storeTrustBundle(); got != "" {
		t.Fatalf("no CA recorded yet: %q", got)
	}
	in.Status.ObjectStore = &ObjectStoreStatus{TLSMode: StoreTLSInternal, TLSCA: "RECORDED"}
	if got := in.storeTrustBundle(); got != "RECORDED" {
		t.Fatalf("internal mode: %q", got)
	}
	in.Spec.ObjectStore.CACert = "OPERATOR"
	if got := in.storeTrustBundle(); got != "OPERATOR" {
		t.Fatalf("operator caCert wins: %q", got)
	}
	in.Spec.ObjectStore.CACert = ""
	in.Spec.ObjectStore.TLS = &StoreTLS{Mode: StoreTLSUpload}
	if got := in.storeTrustBundle(); got != "" {
		t.Fatalf("upload mode trusts the system roots: %q", got)
	}
}
