package externalservice

// registry.go — typed accessors for the "registry" provider kind (config.provider == "registry"): the container
// registry of a platform. Document shape:
//
//	{
//	  "name": "Container registry", "type": "CLOUD", "status": "PUBLIC",
//	  "config": {
//	    "provider": "registry",
//	    "region": "az1", "regions": {"az1": {}},
//	    "services": {"registry": {"az1": true}},
//	    "registry": {
//	      "host": "registry.example.org",  // host[:port] as docker names it, lower case; the audience of every pass
//	      "defaultQuotaGiB": 10,           // what one project may store; absent or 0: 10
//	      "functions": true                // every sandbox machine's firewall opens the registry, so functions can run
//	                                       // its images; a platform run writes it (internal/platformlife/registry_run.go)
//	    }
//	  },
//	  "secret": {"signingKey": "<Ed25519 private key, PKCS#8 PEM>",   // signs the passes; the registry has the public key
//	             "pullKey": "<32 random bytes, base64>"}              // derives the functions' pull passwords, nothing else
//	}
//
// Nothing is created for a project up front: a binding is what lets a project use the registry.

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

const defaultRegistryQuotaGiB = 10

// IsRegistry reports a container registry provider.
func (e *ExternalService) IsRegistry() bool { return e.Provider() == "registry" }

// RegistryConfig is config.registry with the decrypted keys.
type RegistryConfig struct {
	Host       string
	QuotaBytes int64
	Functions  bool
	SigningKey ed25519.PrivateKey
	PullKey    []byte
}

// RegistryConfig reads the provider's settings. An error names what is missing, never a value of a key.
func (e *ExternalService) RegistryConfig() (RegistryConfig, error) {
	m, _ := e.Config["registry"].(map[string]any)
	c := RegistryConfig{Host: str(m["host"])}
	if c.Host == "" {
		return c, errors.New("registry: config.registry.host is empty")
	}
	gib, _ := intFrom(m["defaultQuotaGiB"])
	if gib <= 0 {
		gib = defaultRegistryQuotaGiB
	}
	c.QuotaBytes = int64(gib) << 30
	c.Functions = m["functions"] == true
	block, _ := pem.Decode([]byte(str(e.secretMap()["signingKey"])))
	if block == nil {
		return c, errors.New("registry: secret.signingKey is not PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return c, errors.New("registry: secret.signingKey is not a PKCS#8 key")
	}
	var ok bool
	if c.SigningKey, ok = key.(ed25519.PrivateKey); !ok {
		return c, errors.New("registry: secret.signingKey is not an Ed25519 key")
	}
	if c.PullKey, err = base64.StdEncoding.DecodeString(str(e.secretMap()["pullKey"])); err != nil || len(c.PullKey) < 32 {
		return c, errors.New("registry: secret.pullKey is not base64 of at least 32 bytes")
	}
	return c, nil
}

// RegistryByHost is the registry provider with this host, decrypted, or nil. Two with the same host are an error: a
// registry takes the passes of one key, and a guess would sign with the wrong one.
func (s *Service) RegistryByHost(ctx context.Context, host string) (*ExternalService, error) {
	if host == "" {
		return nil, nil
	}
	found, err := s.repo.find(ctx, pgdoc.M{"type": TypeCloud, "config.provider": "registry", "config.registry.host": host})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	if len(found) > 1 {
		return nil, fmt.Errorf("registry: %d providers have the host %s, remove all but one", len(found), host)
	}
	return s.decrypt(&found[0]), nil
}
