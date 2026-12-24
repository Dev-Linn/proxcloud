package externalservice

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"
)

func TestRegistryConfig(t *testing.T) {
	pemOf := func(key any) string {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}
	_, key, _ := ed25519.GenerateKey(nil)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pull := bytes.Repeat([]byte{7}, 32)
	good := func() *ExternalService {
		return &ExternalService{
			Config: map[string]any{"provider": "registry", "registry": map[string]any{"host": "registry.example.org", "defaultQuotaGiB": 20.0}},
			Secret: map[string]any{"signingKey": pemOf(key), "pullKey": base64.StdEncoding.EncodeToString(pull)},
		}
	}
	c, err := good().RegistryConfig()
	if err != nil || !good().IsRegistry() || c.Host != "registry.example.org" || c.QuotaBytes != 20<<30 || !c.SigningKey.Equal(key) || !bytes.Equal(c.PullKey, pull) {
		t.Fatalf("%v %+v", err, c.Host)
	}
	for _, quota := range []any{nil, 0.0, -5.0} {
		es := good()
		es.Config["registry"].(map[string]any)["defaultQuotaGiB"] = quota
		if c, err := es.RegistryConfig(); err != nil || c.QuotaBytes != 10<<30 {
			t.Errorf("quota %v: %d (%v), want the default of 10 GiB", quota, c.QuotaBytes, err)
		}
	}
	for name, spoil := range map[string]func(config, secret map[string]any){
		"host":           func(c, _ map[string]any) { c["host"] = "" },
		"not PEM":        func(_, s map[string]any) { s["signingKey"] = "leaked-value" },
		"another kind":   func(_, s map[string]any) { s["signingKey"] = pemOf(ec) },
		"no pull key":    func(_, s map[string]any) { delete(s, "pullKey") },
		"short pull key": func(_, s map[string]any) { s["pullKey"] = base64.StdEncoding.EncodeToString([]byte("leaked-value")) },
	} {
		es := good()
		spoil(es.Config["registry"].(map[string]any), es.Secret.(map[string]any))
		if _, err := es.RegistryConfig(); err == nil || strings.Contains(err.Error(), "leaked-value") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
