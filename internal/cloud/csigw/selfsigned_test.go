package csigw

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The API makes the key and certificate once, for the URL's host, as its own CA; a restart keeps them, a start that
// stopped after the key makes both again, and a certificate whose key is lost is refused rather than replaced.
func TestEnsureSelfSigned(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := EnsureSelfSigned(cert, key, "https://192.0.2.7:8444"); err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool}); err != nil || !leaf.IPAddresses[0].Equal(net.ParseIP("192.0.2.7")) {
		t.Fatalf("not its own CA for 192.0.2.7: %v %v", err, leaf.IPAddresses)
	}
	if st, _ := os.Stat(key); st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", st.Mode())
	}
	before, _ := os.ReadFile(cert)
	beforeKey, _ := os.ReadFile(key)
	if err := EnsureSelfSigned(cert, key, "https://192.0.2.7:8444"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(cert); string(after) != string(before) {
		t.Fatal("a restart replaced the certificate the clusters trust")
	}
	// Another address, twice: the same key signs a leaf for every host so far, and a client that trusts the first
	// certificate alone goes on at each of them.
	for _, host := range []string{"other.example", "192.0.2.8"} {
		if CertificateCovers(cert, "https://"+host+":8444") {
			t.Fatalf("%s is covered before the change", host)
		}
		if err := EnsureSelfSigned(cert, key, "https://"+host+":8444"); err != nil {
			t.Fatal(err)
		}
		if !CertificateCovers(cert, "https://"+host+":8444") {
			t.Fatalf("%s is not covered", host)
		}
	}
	changed, _ := os.ReadFile(cert)
	if k, _ := os.ReadFile(key); string(k) != string(beforeKey) {
		t.Fatal("the key changed")
	}
	for _, host := range []string{"192.0.2.7", "other.example", "192.0.2.8"} {
		if err := handshake(t, cert, key, pool, host); err != nil {
			t.Errorf("a cluster that trusts the first certificate, at %s: %v", host, err)
		}
	}
	if err := handshake(t, cert, key, pool, "192.0.2.9"); err == nil {
		t.Error("a host nobody asked for is accepted")
	}
	if err := EnsureSelfSigned(cert, key, "https://192.0.2.8:8444"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(cert); string(after) != string(changed) {
		t.Fatal("a second start at the same address wrote the certificate again")
	}
	if err := os.Remove(cert); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSelfSigned(cert, key, "https://gw.example:8444"); err != nil {
		t.Fatal(err)
	}
	if p, _ := tls.LoadX509KeyPair(cert, key); p.Leaf == nil || p.Leaf.DNSNames[0] != "gw.example" {
		t.Fatal("a key without its certificate was not made again")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSelfSigned(cert, key, "https://gw.example:8444"); err == nil || !strings.Contains(err.Error(), "has no key") {
		t.Fatalf("a certificate without its key: %v", err)
	}
	if err := EnsureSelfSigned(filepath.Join(dir, "a.crt"), filepath.Join(dir, "a.key"), "not a url"); err == nil {
		t.Fatal("no host")
	}
}

// A pair the API did not make (its certificate is no CA) cannot be extended: it stays as it is, the start goes on, and
// CertificateCovers says that it does not fit.
func TestEnsureSelfSignedLeavesAnotherPairAlone(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := EnsureSelfSigned(cert, key, "https://192.0.2.7:8444"); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSelfSigned(cert, key, "https://192.0.2.8:8444"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(cert)
	leaf, _ := pem.Decode(raw)
	alone := pem.EncodeToMemory(leaf) // the leaf without its CA
	if err := os.WriteFile(cert, alone, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSelfSigned(cert, key, "https://192.0.2.9:8444"); err != nil {
		t.Fatalf("the start must go on: %v", err)
	}
	if after, _ := os.ReadFile(cert); string(after) != string(alone) {
		t.Fatal("the certificate was changed")
	}
	if CertificateCovers(cert, "https://192.0.2.9:8444") || !CertificateCovers(cert, "https://192.0.2.8:8444") {
		t.Fatal("CertificateCovers")
	}
	if !CertificateCovers(filepath.Join(dir, "none"), "https://192.0.2.9:8444") {
		t.Fatal("no file here is not a problem")
	}
}

// handshake connects to a server on the pair as a client that trusts roots and calls host.
func handshake(t *testing.T, certFile, keyFile string, roots *x509.CertPool, host string) error {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _ = tls.Server(b, &tls.Config{Certificates: []tls.Certificate{pair}}).Handshake() }()
	return tls.Client(a, &tls.Config{RootCAs: roots, ServerName: host}).Handshake()
}
