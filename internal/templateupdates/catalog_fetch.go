package templateupdates

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

const catalogRepository = "mutex-solutions/proxcloud-vm-catalog"

// catalogRegistryHostRE is a registry host[:port]: DNS labels with hyphens
// inside, no scheme, path, credentials, wildcard or trailing dot, and
// lowercase (Go's URL parser keeps the host's case otherwise). The port is
// 1..65535. IP literals are not shape-checked by this pattern: they are
// parsed with net/netip in validateRegistryIP (a dotted-quad IPv4 or a
// bracketed IPv6 literal, each with an optional port).
var catalogRegistryHostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?$`)

// catalogRegistryPortRE matches ":port", 1..65535 (validateRegistryIP checks
// the port of a bare IPv4 literal and of a bracketed IPv6 literal with it
// anchored as a full match).
const catalogRegistryPortRE = `(?::(6553[0-5]|655[0-2][0-9]|65[0-4][0-9]{2}|6[0-4][0-9]{3}|[1-5][0-9]{4}|[1-9][0-9]{0,3}))?`

// catalogRegistryPortFullRE is the same port check anchored as a full match,
// for the bracketed form validateRegistryIP splits apart by hand.
var catalogRegistryPortFullRE = regexp.MustCompile(`^` + catalogRegistryPortRE + `$`)

// ValidateCatalogRegistryHost checks a PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY
// value: a host[:port] (a DNS name or an IP literal, v4 or bracketed v6), no
// scheme/path/credentials. "" is accepted (the default ghcr.io); anything
// else is a configuration error.
func ValidateCatalogRegistryHost(host string) error {
	if host == "" {
		return nil
	}
	if catalogRegistryHostRE.MatchString(host) || validateRegistryIP(host) == nil {
		return nil
	}
	return catalogCode("catalog_invalid_registry_host")
}

// validateRegistryIP checks an IP-literal host with net/netip: the bare form
// is the dotted-quad IPv4 literal (no octet over 255, no zone, not an
// IPv4-mapped v6 like "::ffff:1.2.3.4"), the bracketed form an IPv6 address —
// a zone is refused in either spelling ("[fd00::1%eth0]" and "[fe80::1%25eth0]":
// a zone cannot be addressed across a URL).
func validateRegistryIP(host string) error {
	invalid := catalogCode("catalog_invalid_registry_host")
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return invalid
		}
		if strings.Contains(host[:end], "%") {
			return invalid // a zone cannot be addressed across a URL
		}
		// The brackets demand a real IPv6 literal: netip reports an
		// IPv4-mapped "::ffff:1.2.3.4" as a 4-byte address (Is6 false,
		// Is4In6 true), which is not one.
		addr, err := netip.ParseAddr(host[1:end])
		if err != nil || !addr.Is6() || addr.Is4In6() {
			return invalid
		}
		port := host[end+1:]
		if port != "" && !catalogRegistryPortFullRE.MatchString(port) {
			return invalid
		}
		return nil
	}
	// The bare form is the dotted-quad IPv4 literal and nothing else: split
	// the port off (netip never sees the colon) and validate both halves. An
	// IPv4-mapped "::ffff:1.2.3.4" is reported as a 4-byte address by netip
	// but carries colons, so the Cut below leaves it unparsable as a v4 host.
	lit, port, _ := strings.Cut(host, ":")
	addr, err := netip.ParseAddr(lit)
	if err != nil || !addr.Is4() || addr.Zone() != "" {
		return invalid
	}
	if strings.Contains(host, ":") && !catalogRegistryPortFullRE.MatchString(":"+port) {
		return invalid
	}
	return nil
}

const defaultCatalogRegistry = "ghcr.io"

// The catalog is public. This client has no dependency on the product GitHub
// integration or its credentials. The anonymous pull token lives for one fetch.
type catalogRegistry struct {
	transport http.RoundTripper
	// host overrides the registry host (PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY,
	// a mirror serving the same repository path, validated by
	// ValidateCatalogRegistryHost); "" is the default ghcr.io.
	host string
}

func (r catalogRegistry) base() string {
	if r.host != "" {
		return "https://" + r.host
	}
	return "https://" + defaultCatalogRegistry
}

func (r catalogRegistry) read(ctx context.Context, path, token, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base()+path, nil)
	if err != nil {
		return nil, catalogCode("catalog_invalid_request")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "proxcloud-vm-catalog")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := http.Client{Transport: r.transport, Timeout: defaultRequestTimeout}
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		// GHCR serves the artifact layers via a signed CDN URL. No other
		// request follows a redirect; never pass the bearer to the CDN.
		if len(via) != 1 || !strings.HasPrefix(req.URL.Path, "/v2/"+catalogRepository+"/blobs/") || next.URL.Scheme != "https" || next.URL.Host != "pkg-containers.githubusercontent.com" || next.URL.User != nil {
			return http.ErrUseLastResponse
		}
		next.Header.Del("Authorization")
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errCatalogUnreachable
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized && token == "" {
		for _, h := range res.Header.Values("WWW-Authenticate") {
			if len(parseChallenge(h)) > 0 {
				return nil, &catalogChallenge{h}
			}
		}
	}
	if res.StatusCode != http.StatusOK {
		return nil, errCatalogUnreachable
	}
	if res.ContentLength > limit {
		return nil, catalogCode("catalog_invalid_size")
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, errCatalogUnreachable
	}
	if len(b) == 0 || int64(len(b)) > limit {
		return nil, catalogCode("catalog_invalid_size")
	}
	return b, nil
}

func catalogDigest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

// errCatalogUnreachable: a registry request that failed, answered non-200 or
// hung up.
var errCatalogUnreachable = catalogCode("catalog_unreachable")

// fetch reads the catalog anonymously. The pull token comes from the fixed
// /token of the registry (ghcr.io and what is compatible with it). Without a
// usable token there the reads go out with none, and a registry that answers
// them 401 with a Bearer challenge names its token endpoint itself.
func (r catalogRegistry) fetch(ctx context.Context, ref string) (catalogBytes, error) {
	if ref != "v1" && !digestRE.MatchString(ref) {
		return catalogBytes{}, catalogCode("catalog_invalid_reference")
	}
	q := url.Values{"scope": {catalogPullScope}, "service": {r.hostOr(defaultCatalogRegistry)}}
	token, err := r.token(ctx, "/token?"+q.Encode())
	if err == nil {
		return r.fetchWithToken(ctx, ref, token)
	}
	// Another registry may serve anything at /token (a web page, for one), so
	// every answer without a token counts as none; ghcr.io must not.
	if r.host == "" && !errors.Is(err, errCatalogUnreachable) {
		return catalogBytes{}, err
	}
	raw, err := r.fetchWithToken(ctx, ref, "")
	var refused *catalogChallenge
	if !errors.As(err, &refused) {
		return raw, err
	}
	path, err := r.realmPath(refused.header)
	if err != nil {
		return catalogBytes{}, err
	}
	if token, err = r.token(ctx, path); err != nil {
		return catalogBytes{}, err
	}
	return r.fetchWithToken(ctx, ref, token)
}

const catalogPullScope = "repository:" + catalogRepository + ":pull"

// catalogChallenge is a read without a token that was answered 401 with a
// Bearer challenge. It is errCatalogUnreachable to everything but fetch.
type catalogChallenge struct{ header string }

func (*catalogChallenge) Error() string { return errCatalogUnreachable.Error() }
func (*catalogChallenge) Unwrap() error { return errCatalogUnreachable }

// realmPath is the token request a challenge asks for, as a path on the
// registry's own host. The realm is remote input: any other host, scheme or
// port is refused, so an answer of the registry cannot aim the API's requests
// at another address. The scope is always our own; only service is echoed.
func (r catalogRegistry) realmPath(challenge string) (string, error) {
	host := func(s string) string { return strings.TrimSuffix(strings.ToLower(s), ":443") }
	params := parseChallenge(challenge)
	u, err := url.Parse(params["realm"])
	if err != nil || u.Scheme != "https" || u.User != nil || host(u.Host) != host(r.hostOr(defaultCatalogRegistry)) {
		return "", catalogCode("catalog_token_realm_refused")
	}
	q := u.Query()
	q.Set("scope", catalogPullScope)
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	u.RawQuery = q.Encode()
	return u.RequestURI(), nil
}

// token reads one anonymous pull token from a path of the registry.
func (r catalogRegistry) token(ctx context.Context, path string) (string, error) {
	b, err := r.read(ctx, path, "", "application/json", 16<<10)
	if err != nil {
		return "", err
	}
	var response struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"` // the OAuth2 name; a registry may send either
	}
	bad := json.Unmarshal(b, &response) != nil
	if response.Token == "" {
		response.Token = response.AccessToken
	}
	if bad || response.Token == "" || len(response.Token) > maxPullTokenBytes || strings.ContainsAny(response.Token, " \t\r\n") {
		return "", catalogCode("catalog_invalid_token_response")
	}
	return response.Token, nil
}

func (r catalogRegistry) hostOr(fallback string) string {
	if r.host != "" {
		return r.host
	}
	return fallback
}

func (r catalogRegistry) fetchWithToken(ctx context.Context, ref, token string) (catalogBytes, error) {
	var (
		raw catalogBytes
		err error
	)
	if ref != "v1" && !digestRE.MatchString(ref) {
		return raw, catalogCode("catalog_invalid_reference")
	}
	manifest := func(reference string) ([]byte, error) {
		path := "/v2/" + catalogRepository + "/manifests/"
		if !digestRE.MatchString(reference) {
			pointer, err := r.read(ctx, path+reference, token, MediaOCIManifest, catalogManifestLimit)
			if err != nil {
				return nil, err
			}
			reference = catalogDigest(pointer)
		}
		b, err := r.read(ctx, path+reference, token, MediaOCIManifest, catalogManifestLimit)
		if err != nil {
			return nil, err
		}
		if err := checkCatalogManifest(b, reference); err != nil {
			return nil, err
		}
		return b, nil
	}
	blob := func(m []byte, kind, title, media string, limit int64) ([]byte, error) {
		d, err := catalogLayer(m, kind, title, media, limit)
		if err != nil {
			return nil, err
		}
		b, err := r.read(ctx, "/v2/"+catalogRepository+"/blobs/"+d.Digest, token, "application/octet-stream", d.Size)
		if err != nil {
			return nil, err
		}
		if int64(len(b)) != d.Size || catalogDigest(b) != d.Digest {
			return nil, catalogCode("catalog_digest_mismatch")
		}
		return b, nil
	}
	raw.Manifest, err = manifest(ref)
	if err != nil {
		return catalogBytes{}, err
	}
	raw.Document, err = blob(raw.Manifest, catalogArtifactType, "catalog.json", catalogLayerType, maxCatalogBytes)
	if err != nil {
		return catalogBytes{}, err
	}
	// Read only a bounded, validated serial to locate the detached bundle.
	// No document fields become usable until the store verifies provenance.
	obj, err := strictObject(raw.Document)
	serial, _ := strOf(obj["serial"])
	if _, ok := catalogStamp(serial); err != nil || !ok {
		return catalogBytes{}, catalogCode("catalog_invalid_serial")
	}
	bundleManifest, err := manifest("v1-" + serial + "-bundle")
	if err != nil {
		return catalogBytes{}, err
	}
	raw.Bundle, err = blob(bundleManifest, catalogBundleType, "bundle.json", catalogBundleLayerType, catalogBundleLimit)
	if err != nil {
		return catalogBytes{}, err
	}
	return raw, nil
}
