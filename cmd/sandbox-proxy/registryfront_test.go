package main

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The names are the ones the chart proxcloud-registry sets. A setting that is missing or wrong ends the process with its
// name, instead of a front that serves without a wall.
func TestRegistryFrontConfig(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	key := filepath.Join(t.TempDir(), "pass.pub")
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	with := func(k, v string) func(string) string {
		env := map[string]string{"REGISTRY_HOST": "registry.example.org", "REGISTRY_PORTAL_URL": "https://portal.example.org",
			"REGISTRY_UPSTREAM": "http://127.0.0.1:5000", "REGISTRY_DATA_DIR": "/data", "REGISTRY_PUBLIC_KEY_FILE": key, "REGISTRY_TLS_DIR": "/tls"}
		env[k] = v
		return func(k string) string { return env[k] }
	}
	c, err := registryFrontConfig(with("", ""), slog.New(slog.DiscardHandler))
	if err != nil || c.Host != "registry.example.org" || c.PortalURL != "https://portal.example.org" || c.Zot != "http://127.0.0.1:5000" ||
		c.Storage != "/data" || !c.PassKey.Equal(pub) || c.UploadsPerProject != 8 {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err = registryFrontConfig(with("REGISTRY_UPLOADS_PER_PROJECT", "3"), nil); err != nil || c.UploadsPerProject != 3 {
		t.Errorf("uploads %d, %v", c.UploadsPerProject, err)
	}
	for k, v := range map[string]string{"REGISTRY_HOST": "", "REGISTRY_PORTAL_URL": "", "REGISTRY_UPSTREAM": "", "REGISTRY_DATA_DIR": "",
		"REGISTRY_PUBLIC_KEY_FILE": "/does/not/exist", "REGISTRY_TLS_DIR": "", "REGISTRY_UPLOADS_PER_PROJECT": "0"} {
		if _, err := registryFrontConfig(with(k, v), nil); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s=%q: %v", k, v, err)
		}
	}
}
