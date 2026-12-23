package csigw

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// selfSignedFor is how long a self-signed gateway certificate lasts. The clusters' controllers trust it as their CA,
// so a new one means a new Secret for every cluster: it is made once and kept. When the gateway's address changes, its
// key signs a certificate for the new host (coverHost), so what the clusters trust stays the same.
const selfSignedFor = 10 * 365 * 24 * time.Hour

// EnsureSelfSigned writes an ECDSA P-256 key to keyFile and a self-signed certificate for gatewayURL's host to
// certFile, unless the certificate exists already: a restart keeps the one the clusters trust. The key is written
// first, so a key without its certificate is from a start that stopped half-way and is made again; a certificate
// without its key is refused. The certificate is its own CA. A pair that is there and does not cover the URL's host
// gets a new leaf (coverHost); one that cannot be extended is left as it is with a warning, and never stops the start:
// CertificateCovers then says so to the operator.
func EnsureSelfSigned(certFile, keyFile, gatewayURL string) error {
	_, certErr := os.Stat(certFile)
	_, keyErr := os.Stat(keyFile)
	switch {
	case certErr == nil && keyErr == nil:
		if err := coverHost(certFile, keyFile, gatewayURL); err != nil {
			slog.Warn("csi gateway: the certificate does not cover the host of the gateway's URL and was left as it is", "url", gatewayURL, "certificate", certFile, "err", err)
		}
		return nil
	case certErr == nil:
		return fmt.Errorf("csi gateway: certificate %s has no key %s: restore the key, or remove both to make a new pair (every cluster then needs its gateway Secret again)", certFile, keyFile)
	case !errors.Is(certErr, os.ErrNotExist):
		return certErr
	}
	u, err := url.Parse(gatewayURL)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("csi gateway: no host in %q for the certificate", gatewayURL)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: u.Hostname(), Organization: []string{"ProxCloud gateway"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(selfSignedFor),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	addHost(tmpl, u.Hostname())
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	// The key first: a certificate on disk is what says the pair is complete.
	if err := writeFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	return writeFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

func addHost(c *x509.Certificate, host string) {
	if ip := net.ParseIP(host); ip != nil {
		c.IPAddresses = append(c.IPAddresses, ip)
	} else {
		c.DNSNames = append(c.DNSNames, host)
	}
}

// coverHost makes the pair serve the host of gatewayURL too, without a new trust root: the key that is kept signs a
// new leaf for the previous leaf's hosts and this one, and certFile becomes that leaf followed by the CA the clusters
// already trust. A cluster that still calls the old address goes on. Nothing is written when the leaf covers the host.
func coverHost(certFile, keyFile, gatewayURL string) error {
	u, err := url.Parse(gatewayURL)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("no host in %q", gatewayURL)
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	if leaf.VerifyHostname(u.Hostname()) == nil {
		return nil
	}
	ca, err := x509.ParseCertificate(pair.Certificate[len(pair.Certificate)-1])
	if err != nil {
		return err
	}
	key, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return errors.New("its key cannot sign")
	}
	if pub, ok := ca.PublicKey.(interface{ Equal(crypto.PublicKey) bool }); !ca.IsCA || !ok || !pub.Equal(key.Public()) {
		return errors.New("its last certificate is not a CA of this key: issue a certificate for the host")
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: u.Hostname(), Organization: []string{"ProxCloud gateway"}},
		NotBefore:             time.Now().UTC().Add(-time.Hour),
		NotAfter:              ca.NotAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           leaf.IPAddresses,
		DNSNames:              leaf.DNSNames,
	}
	addHost(tmpl, u.Hostname())
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, key.Public(), key)
	if err != nil {
		return err
	}
	out := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})...)
	return writeFile(certFile, out, 0o644)
}

// CertificateCovers reports whether the certificate in certFile is for the host of gatewayURL. A file that is not there
// (a replica that does not serve the gateway) or cannot be read says nothing, and nothing is not a problem.
func CertificateCovers(certFile, gatewayURL string) bool {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return true
	}
	block, _ := pem.Decode(raw)
	u, err := url.Parse(gatewayURL)
	if block == nil || err != nil {
		return true
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	return err != nil || leaf.VerifyHostname(u.Hostname()) == nil
}

// writeFile writes through a temporary file in the same directory, so a crash leaves the old state or the new one.
func writeFile(name string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
