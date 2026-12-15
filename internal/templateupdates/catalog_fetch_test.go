package templateupdates

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type catalogTransport func(*http.Request) (*http.Response, error)

func (f catalogTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func catalogReply(req *http.Request, b []byte, status int) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: req, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b))}
}

func TestCatalogAnonymousFetch(t *testing.T) {
	doc := catalogFixture(t)
	manifest := catalogTestManifest(t, doc)
	bundle := []byte(`{"test":"fixture only"}`)
	bundleManifest, err := json.Marshal(Manifest{SchemaVersion: 2, MediaType: MediaOCIManifest, Config: &Descriptor{MediaType: catalogBundleType}, Layers: []Descriptor{layer("bundle.json", catalogBundleLayerType, bundle)}})
	if err != nil {
		t.Fatal(err)
	}
	base := "/v2/" + catalogRepository
	for _, ref := range []string{"v1", catalogDigest(manifest)} {
		t.Run(ref, func(t *testing.T) {
			calls := map[string]int{}
			reg := catalogRegistry{transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
				path := req.URL.Path
				calls[path]++
				if req.Method != "GET" || req.URL.Scheme != "https" {
					t.Fatalf("unexpected request %s %s", req.Method, path)
				}
				if req.URL.Host == "pkg-containers.githubusercontent.com" && path == "/copy" {
					if req.Header.Get("Authorization") != "" {
						t.Fatal("authorization reached blob CDN")
					}
					return catalogReply(req, doc, 200), nil
				}
				if req.URL.Host != "ghcr.io" {
					t.Fatalf("unexpected host %s", req.URL.Host)
				}
				if path == "/token" {
					q := req.URL.Query()
					if req.Header.Get("Authorization") != "" || q.Get("scope") != "repository:"+catalogRepository+":pull" || q.Get("service") != "ghcr.io" || len(q) != 2 {
						t.Fatal("unexpected token request")
					}
					return catalogReply(req, []byte(`{"token":"anonymous-example"}`), 200), nil
				}
				if req.Header.Get("Authorization") != "Bearer anonymous-example" {
					t.Fatal("expected scoped token")
				}
				switch path {
				case base + "/manifests/v1", base + "/manifests/" + catalogDigest(manifest):
					return catalogReply(req, manifest, 200), nil
				case base + "/blobs/" + catalogDigest(doc):
					res := catalogReply(req, nil, 307)
					res.Header.Set("Location", "https://pkg-containers.githubusercontent.com/copy")
					return res, nil
				case base + "/manifests/v1-20261211093000-bundle", base + "/manifests/" + catalogDigest(bundleManifest):
					return catalogReply(req, bundleManifest, 200), nil
				case base + "/blobs/" + catalogDigest(bundle):
					return catalogReply(req, bundle, 200), nil
				default:
					t.Fatalf("unexpected path %s", path)
					return nil, nil
				}
			})}
			got, err := reg.fetch(t.Context(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Manifest, manifest) || !bytes.Equal(got.Document, doc) || !bytes.Equal(got.Bundle, bundle) {
				t.Fatal("changed bytes")
			}
			if calls["/token"] != 1 || calls[base+"/manifests/"+catalogDigest(manifest)] != 1 || calls[base+"/manifests/"+catalogDigest(bundleManifest)] != 1 || (calls[base+"/manifests/v1"] == 1) != (ref == "v1") {
				t.Fatal(calls)
			}
		})
	}
}

func TestCatalogReadLimitsAndRedirects(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		location string
		size     int64
		want     string
	}{
		{"missing", 404, "", -1, "catalog_unreachable"},
		{"wrong host", 307, "https://example.org/copy", -1, "catalog_unreachable"},
		{"downgrade", 302, "http://pkg-containers.githubusercontent.com/copy", -1, "catalog_unreachable"},
		{"declared size", 200, "", 65, "catalog_invalid_size"},
		{"unknown size", 200, "", -1, "catalog_invalid_size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			reg := catalogRegistry{transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				res := catalogReply(req, bytes.Repeat([]byte("a"), 65), tc.status)
				res.ContentLength = tc.size
				res.Header.Set("Location", tc.location)
				return res, nil
			})}
			_, err := reg.read(t.Context(), "/v2/"+catalogRepository+"/blobs/"+dg('a'), "test", "application/octet-stream", 64)
			if calls != 1 || err == nil || err.Error() != tc.want {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestCatalogFetchRejectsInconsistentBytes(t *testing.T) {
	doc := catalogFixture(t)
	manifest := catalogTestManifest(t, doc)
	for _, tc := range []struct {
		name, ref, want string
		calls           int
	}{
		{"unexpected reference", "latest", "catalog_invalid_reference", 0},
		{"pin", dg('a'), "catalog_digest_mismatch", 2},
		{"pointer drift", "v1", "catalog_digest_mismatch", 3},
		{"layer mismatch", catalogDigest(manifest), "catalog_digest_mismatch", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			reg := catalogRegistry{transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Path == "/token" {
					return catalogReply(req, []byte(`{"token":"anonymous-example"}`), 200), nil
				}
				if strings.Contains(req.URL.Path, "/blobs/") {
					return catalogReply(req, []byte("wrong"), 200), nil
				}
				if tc.ref == "v1" && calls == 3 {
					return catalogReply(req, []byte("changed"), 200), nil
				}
				return catalogReply(req, manifest, 200), nil
			})}
			_, err := reg.fetch(context.Background(), tc.ref)
			if calls != tc.calls || err == nil || err.Error() != tc.want {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}
