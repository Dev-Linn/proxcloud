// Package pve is a purpose-built Proxmox VE API client — no SDK. It speaks the
// api2/json surface: form-encoded mutations, a {"data": ...} envelope, and a UPID
// task id returned by every asynchronous mutation (WaitTask polls it to completion).
//
// Auth is a single admin API token (header `Authorization: PVEAPIToken=user@realm!tokenid=secret`);
// tenancy is enforced platform-side (the ceph-s3 precedent): every list is filtered by pool and
// every mutation re-verifies ownership against the platform's cached row, because vnets,
// firewall groups and PCI mappings have no pool scoping in Proxmox at all.
//
// TLS: homelab clusters run self-signed certs; Config.Fingerprint pins the server cert by its
// SHA-256 fingerprint (the same scheme `pvesh`/PVE itself uses between nodes). A CA-signed
// endpoint needs neither.
package pve

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Config is everything needed to reach one PVE cluster. Assembled by
// externalservice.PVEConfig() from the externalService doc (config + decrypted secret).
type Config struct {
	// APIURL is the base URL up to and including the host:port, e.g. "https://pve1.lab:8006".
	// "/api2/json" is appended here — operators paste the UI origin.
	APIURL string
	// APIURLs are other nodes (or a VIP) to fail over to when the current one is unreachable. Nodes have different
	// certificates: use CACert, a single Fingerprint only ever matches one of them.
	APIURLs []string
	// CACert (PEM) pins the cluster CA: any certificate it signed is accepted, whatever the host name. It takes
	// precedence over Fingerprint. PVE's is /etc/pve/pve-root-ca.pem.
	CACert string
	// TokenID is the full token identity "user@realm!tokenid" (config side, not secret).
	TokenID string
	// Secret is the token's secret UUID (secret side, encrypted at rest).
	Secret string
	// Fingerprint pins the server certificate: SHA-256, colon-separated hex, case-insensitive
	// (the format `pvenode cert info` prints). Empty + InsecureTLS=false → system CA pool.
	Fingerprint string
	// InsecureTLS skips all certificate verification. Last resort; Fingerprint is the
	// homelab-grade option.
	InsecureTLS bool
	// TimeoutSeconds bounds each HTTP call (not task waits). Default 30.
	TimeoutSeconds int
	// Optional explicit global READ-ONLY inventory credential for server seed cleanup.
	// Same endpoints/TLS policy; never auto-minted or used for writes.
	SeedInventoryTokenID string
	SeedInventorySecret  string
	// ReservedPlatformMemory is Service.ReservedPlatformMemory.
	ReservedPlatformMemory map[string]int64
}

// Client is a thin transport over one PVE cluster's API.
type Client struct {
	bases []string // ".../api2/json", the configured order
	token string   // "PVEAPIToken=user@realm!tokenid=secret"
	http  *http.Client
}

// lastGood remembers per endpoint list which one answered last. A Client lives for one request, and without this each
// of them would wait out a dial to the dead node first.
var lastGood sync.Map

func (c *Client) goodIndex() int {
	if v, ok := lastGood.Load(strings.Join(c.bases, "|")); ok {
		if i := v.(int); i < len(c.bases) {
			return i
		}
	}
	return 0
}

// APIError is a non-2xx response from PVE. Proxmox reports parameter errors in an
// `errors` map and everything else in the HTTP status line.
type APIError struct {
	Status  int
	Message string
	Errors  map[string]string
}

func (e *APIError) Error() string {
	if len(e.Errors) > 0 {
		parts := make([]string, 0, len(e.Errors))
		for k, v := range e.Errors {
			parts = append(parts, k+": "+strings.TrimSpace(v))
		}
		return fmt.Sprintf("pve: %d %s (%s)", e.Status, e.Message, strings.Join(parts, "; "))
	}
	return fmt.Sprintf("pve: %d %s", e.Status, e.Message)
}

// IsForbidden reports a privilege the API token lacks.
func IsForbidden(err error) bool {
	ae, ok := err.(*APIError)
	return ok && ae.Status == http.StatusForbidden
}

// IsUnauthorized reports whether PVE did not accept the token: it was deleted, or its secret is another one.
func IsUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

// IsNotFound reports whether err is a PVE 404 (or a "does not exist" 500 — PVE is
// inconsistent: a missing vmid is a 500 "Configuration file ... does not exist",
// and per-parameter misses land in the errors map instead of the status line).
// IsNodeUnreachable: the API node answered, but could not reach the node that holds the object (HTTP 595/596).
func IsNodeUnreachable(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == 595 || ae.Status == 596)
}

func IsNotFound(err error) bool {
	ae, ok := err.(*APIError)
	if !ok {
		return false
	}
	if ae.Status == http.StatusNotFound {
		return true
	}
	return ae.Status == http.StatusInternalServerError && strings.Contains(ae.Error(), "does not exist")
}

// Endpoints are the API base URLs a client of the configuration uses, in the order it tries them, each once.
func (cfg Config) Endpoints() []string {
	var bases []string
	for _, u := range append([]string{cfg.APIURL}, cfg.APIURLs...) {
		base := strings.TrimRight(strings.TrimSpace(u), "/")
		if base == "" {
			continue
		}
		if !strings.HasSuffix(base, "/api2/json") {
			base += "/api2/json"
		}
		if !slices.Contains(bases, base) {
			bases = append(bases, base)
		}
	}
	return bases
}

// New builds a Client. It performs no network I/O — Version() is the connectivity probe.
func New(cfg Config) (*Client, error) {
	bases := cfg.Endpoints()
	if len(bases) == 0 {
		return nil, fmt.Errorf("pve: apiUrl is required")
	}
	if cfg.TokenID == "" || cfg.Secret == "" {
		return nil, fmt.Errorf("pve: tokenId and secret are required")
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{
		bases: bases,
		token: AuthHeaderFor(cfg),
		http: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig: TLSConfigFor(cfg),
				// A dead node never refuses: without a short dial timeout failover would take the whole call timeout.
				DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			},
		},
	}, nil
}

// AuthHeaderFor renders the API-token Authorization header value (also used by
// the platform console proxy when dialing vncwebsocket).
func AuthHeaderFor(cfg Config) string {
	return "PVEAPIToken=" + cfg.TokenID + "=" + cfg.Secret
}

// TLSConfigFor builds the cluster's TLS config: fingerprint pin, insecure, or
// system CA (also used by the console proxy transport).
func TLSConfigFor(cfg Config) *tls.Config {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	switch {
	case cfg.InsecureTLS:
		tlsCfg.InsecureSkipVerify = true
	case cfg.CACert != "":
		// The cluster CA signs every node's certificate, for names we do not address it by (IPs, a VIP). So: chain
		// checked here, host name not.
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM([]byte(cfg.CACert))
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return fmt.Errorf("pve: no peer certificate")
			}
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			inter := x509.NewCertPool()
			for _, r := range raw[1:] {
				if c, err := x509.ParseCertificate(r); err == nil {
					inter.AddCert(c)
				}
			}
			if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
				return &tls.CertificateVerificationError{UnverifiedCertificates: []*x509.Certificate{leaf}, Err: err}
			}
			return nil
		}
	case cfg.Fingerprint != "":
		want := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(cfg.Fingerprint), ":", ""))
		// Fingerprint pinning: chain verification is disabled and replaced by an exact
		// SHA-256 match on the leaf certificate — self-signed PVE certs never chain.
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return fmt.Errorf("pve: no peer certificate")
			}
			sum := sha256.Sum256(raw[0])
			if hex.EncodeToString(sum[:]) != want {
				err := fmt.Errorf("pve: certificate fingerprint mismatch")
				if leaf, perr := x509.ParseCertificate(raw[0]); perr == nil {
					return &tls.CertificateVerificationError{UnverifiedCertificates: []*x509.Certificate{leaf}, Err: err}
				}
				return err
			}
			return nil
		}
	}
	return tlsCfg
}

// PresentedFingerprint is the SHA-256 fingerprint of the certificate a server presented when err is its refusal, in
// the form Config.Fingerprint takes and `pvenode cert info` prints; "" for any other error. The pins above report a
// refusal the way crypto/tls reports its own, so this covers the system CA pool, CACert and Fingerprint alike.
// Pinning what a server presents is trust on first use: only a comparison on the node makes it more than that.
func PresentedFingerprint(err error) string {
	var ce *tls.CertificateVerificationError
	if !errors.As(err, &ce) || len(ce.UnverifiedCertificates) == 0 {
		return ""
	}
	sum := sha256.Sum256(ce.UnverifiedCertificates[0].Raw)
	return strings.ToUpper(strings.ReplaceAll(fmt.Sprintf("% x", sum[:]), " ", ":"))
}

// clusterFirewallLocks holds one writer slot per endpoint list: a write to the datacenter's firewall file waits for
// the one before it. Proxmox takes one cluster-wide lock for every change of cluster.fw (rules, groups, IP sets,
// aliases, options); writers that meet there wait up to 10 s and then get a 500 (spike V8: four writers at once, 14
// of 1,170 writes). This covers every writer by construction: tenant rules, the isolation rules, sandbox and worker
// groups, member sets, all of them reach Proxmox through do.
// ponytail: one slot per API process. Two replicas are two writers again; the retry below turns what that costs into
// a wait, and a lock in the database is the upgrade if replicas ever meet there often.
var clusterFirewallLocks sync.Map

// clusterFirewallTries and clusterFirewallPause bound the retry of a write Proxmox refused for its lock: the write did
// not run, so it is sent again, and only after the last try is the caller told to try again.
var (
	clusterFirewallTries = 3
	clusterFirewallPause = time.Second
)

// ErrFirewallBusy is a write to the datacenter's firewall file that Proxmox kept refusing for its lock: nothing was
// written, and the caller may try again.
var ErrFirewallBusy = &ConflictError{Msg: "The firewall is busy with other changes. Try again in a moment"}

func isClusterFirewallWrite(method, path string) bool {
	return method != http.MethodGet && strings.HasPrefix(path, "/cluster/firewall/")
}

// isFirewallLockTimeout: Proxmox could not take cluster.fw's lock in time ("cfs-lock 'firewall-cluster' error: got
// lock request timeout"), so the write was not done. Proxmox adds the "cfs-lock '<id>' error:" prefix only when the
// lock itself failed; the same words under another lock id come from inside a write that may have run, so only
// cluster.fw's own lock counts.
func isFirewallLockTimeout(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusInternalServerError &&
		strings.Contains(ae.Message, "cfs-lock 'firewall-cluster' error: got lock request timeout")
}

// do performs one API call. form is sent urlencoded for POST/PUT and as the query
// string for GET/DELETE. out (if non-nil) receives the unmarshalled "data" field.
// A write to the datacenter's firewall file waits for the provider's writer slot and is sent again while Proxmox
// answers that its own lock timed out.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, out any) error {
	if !isClusterFirewallWrite(method, path) {
		return c.send(ctx, method, path, form, out)
	}
	v, _ := clusterFirewallLocks.LoadOrStore(strings.Join(c.bases, "|"), make(chan struct{}, 1))
	slot := v.(chan struct{})
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-slot }()
	for try := 1; ; try++ {
		err := c.send(ctx, method, path, form, out)
		if !isFirewallLockTimeout(err) {
			return err
		}
		if try >= clusterFirewallTries {
			return ErrFirewallBusy
		}
		select {
		case <-time.After(clusterFirewallPause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// send performs one API call, failing over to another endpoint where that is safe.
func (c *Client) send(ctx context.Context, method, path string, form url.Values, out any) error {
	start := c.goodIndex()
	var err error
	for i := range c.bases {
		idx := (start + i) % len(c.bases)
		if err = c.doOne(ctx, c.bases[idx], method, path, form, out); !shouldFailOver(err, method) {
			if err == nil && idx != start {
				lastGood.Store(strings.Join(c.bases, "|"), idx)
			}
			return err
		}
	}
	return err
}

// shouldFailOver: another node can serve this. A connection that never opened means the request was not sent, so any
// method may retry. After that only a read: a mutation that lost its connection may have run. A node that lost quorum
// answers, but refuses writes, and any other node may still have it.
func shouldFailOver(err error, method string) bool {
	if err == nil {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status >= 500 && strings.Contains(ae.Error(), "no quorum")
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	return method == http.MethodGet
}

func (c *Client) doOne(ctx context.Context, base, method, path string, form url.Values, out any) error {
	u := base + path
	var body io.Reader
	if form != nil {
		if method == http.MethodGet || method == http.MethodDelete {
			u += "?" + form.Encode()
		} else {
			body = strings.NewReader(form.Encode())
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("pve: %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("pve: read %s: %w", path, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		ae := &APIError{Status: res.StatusCode, Message: strings.TrimSpace(strings.TrimPrefix(res.Status, fmt.Sprintf("%d", res.StatusCode)))}
		var env struct {
			Errors map[string]string `json:"errors"`
		}
		if json.Unmarshal(raw, &env) == nil {
			ae.Errors = env.Errors
		}
		return ae
	}
	if out == nil {
		return nil
	}
	if whole, ok := out.(*wholeAnswer); ok {
		if err := json.Unmarshal(raw, whole); err != nil {
			return fmt.Errorf("pve: decode %s: %w", path, err)
		}
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("pve: decode %s: %w", path, err)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("pve: decode %s data: %w", path, err)
	}
	return nil
}

// doBody performs a call with a ready-made body (a multipart upload).
func (c *Client) doBody(ctx context.Context, method, path string, body io.Reader, contentType string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL()+path, body)
	if err != nil {
		return err
	}
	return c.sendBody(c.http, req, contentType, out)
}

// sendBody sends a request with a body on client and reads the answer.
func (c *Client) sendBody(client *http.Client, req *http.Request, contentType string, out any) error {
	method, path := req.Method, strings.TrimPrefix(req.URL.Path, "/api2/json")
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Content-Type", contentType)
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("pve: %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("pve: read %s: %w", path, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		ae := &APIError{Status: res.StatusCode, Message: strings.TrimSpace(strings.TrimPrefix(res.Status, fmt.Sprintf("%d", res.StatusCode)))}
		var env struct {
			Errors map[string]string `json:"errors"`
		}
		if json.Unmarshal(raw, &env) == nil {
			ae.Errors = env.Errors
		}
		return ae
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("pve: decode %s: %w", path, err)
	}
	if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

func (c *Client) get(ctx context.Context, path string, form url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, form, out)
}

func (c *Client) post(ctx context.Context, path string, form url.Values, out any) error {
	return c.do(ctx, http.MethodPost, path, form, out)
}

func (c *Client) put(ctx context.Context, path string, form url.Values, out any) error {
	return c.do(ctx, http.MethodPut, path, form, out)
}

func (c *Client) delete(ctx context.Context, path string, form url.Values, out any) error {
	return c.do(ctx, http.MethodDelete, path, form, out)
}

// postTask performs a mutation that returns a UPID.
func (c *Client) postTask(ctx context.Context, path string, form url.Values) (UPID, error) {
	var upid UPID
	if err := c.post(ctx, path, form, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

func (c *Client) deleteTask(ctx context.Context, path string, form url.Values) (UPID, error) {
	var upid UPID
	if err := c.delete(ctx, path, form, &upid); err != nil {
		return "", err
	}
	return upid, nil
}

// Raw performs one call and returns the "data" field as PVE sent it (nil for a null answer). The CSI gateway
// forwards the answers of the calls it allows with it.
func (c *Client) Raw(ctx context.Context, method, path string, form url.Values) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.do(ctx, method, path, form, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Version probes connectivity + auth. GET /version.
func (c *Client) Version(ctx context.Context) (map[string]any, error) {
	var v map[string]any
	if err := c.get(ctx, "/version", nil, &v); err != nil {
		return nil, err
	}
	return v, nil
}
