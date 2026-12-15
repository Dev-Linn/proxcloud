package templateupdates

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const catalogRepository = "mutex-solutions/proxcloud-vm-catalog"

// The catalog is public. This client has no dependency on the product GitHub
// integration or its credentials. The anonymous pull token lives for one fetch.
type catalogRegistry struct {
	transport http.RoundTripper
}

func (r catalogRegistry) read(ctx context.Context, path, token, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ghcr.io"+path, nil)
	if err != nil {
		return nil, errors.New("catalog_invalid_request")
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
		return nil, errors.New("catalog_unreachable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("catalog_unreachable")
	}
	if res.ContentLength > limit {
		return nil, errors.New("catalog_invalid_size")
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, errors.New("catalog_unreachable")
	}
	if len(b) == 0 || int64(len(b)) > limit {
		return nil, errors.New("catalog_invalid_size")
	}
	return b, nil
}

func catalogDigest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func (r catalogRegistry) fetch(ctx context.Context, ref string) (catalogBytes, error) {
	var raw catalogBytes
	if ref != "v1" && !digestRE.MatchString(ref) {
		return raw, errors.New("catalog_invalid_reference")
	}
	q := url.Values{"scope": {"repository:" + catalogRepository + ":pull"}, "service": {"ghcr.io"}}
	auth, err := r.read(ctx, "/token?"+q.Encode(), "", "application/json", 16<<10)
	if err != nil {
		return raw, err
	}
	var response struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(auth, &response) != nil || response.Token == "" || len(response.Token) > maxPullTokenBytes || strings.ContainsAny(response.Token, " \t\r\n") {
		return raw, errors.New("catalog_invalid_token_response")
	}
	manifest := func(reference string) ([]byte, error) {
		path := "/v2/" + catalogRepository + "/manifests/"
		if !digestRE.MatchString(reference) {
			pointer, err := r.read(ctx, path+reference, response.Token, MediaOCIManifest, catalogManifestLimit)
			if err != nil {
				return nil, err
			}
			reference = catalogDigest(pointer)
		}
		b, err := r.read(ctx, path+reference, response.Token, MediaOCIManifest, catalogManifestLimit)
		if err != nil {
			return nil, err
		}
		if catalogDigest(b) != reference {
			return nil, errors.New("catalog_digest_mismatch")
		}
		return b, nil
	}
	blob := func(m []byte, kind, title, media string, limit int64) ([]byte, error) {
		d, err := catalogLayer(m, kind, title, media, limit)
		if err != nil {
			return nil, err
		}
		b, err := r.read(ctx, "/v2/"+catalogRepository+"/blobs/"+d.Digest, response.Token, "application/octet-stream", d.Size)
		if err != nil {
			return nil, err
		}
		if int64(len(b)) != d.Size || catalogDigest(b) != d.Digest {
			return nil, errors.New("catalog_digest_mismatch")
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
		return catalogBytes{}, errors.New("catalog_invalid_serial")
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
