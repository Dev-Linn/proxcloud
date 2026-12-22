package function

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	resolveRepo  = "ghcr.io/acme/api"
	resolveIndex = "application/vnd.oci.image.index.v1+json"
)

var resolveDigest = "sha256:" + strings.Repeat("c", 64)

// testRegistry is a registry with its token endpoint on another server, as Docker Hub's is, and evil: a third host
// that nothing may ever reach.
type testRegistry struct {
	resolver                 *RegistryResolver
	token, manifest          http.HandlerFunc
	tokens, heads, gets, bad atomic.Int32
	evil                     *httptest.Server
}

func newTestRegistry(t *testing.T) *testRegistry {
	t.Helper()
	reg := &testRegistry{}
	reg.token = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"token":"anonymous-token"}`) }
	reg.manifest = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", resolveIndex)
		w.Header().Set("Docker-Content-Digest", resolveDigest)
	}
	server := func(h http.HandlerFunc) *httptest.Server {
		s := httptest.NewTLSServer(h)
		t.Cleanup(s.Close)
		return s
	}
	auth := server(func(w http.ResponseWriter, r *http.Request) {
		reg.tokens.Add(1)
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/token" || len(q) != 2 || q.Get("service") != "test-service" ||
			q.Get("scope") != "repository:acme/api:pull" || len(r.Header["Authorization"])+len(r.Header["Cookie"]) != 0 {
			t.Errorf("token request: %s %s %v", r.Method, r.URL, r.Header)
		}
		reg.token(w, r)
	})
	api := server(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			reg.heads.Add(1)
		} else {
			reg.gets.Add(1)
		}
		if r.URL.RequestURI() != "/v2/acme/api/manifests/main" || r.Header.Get("Authorization") != "Bearer anonymous-token" ||
			!slices.Equal(strings.Split(r.Header.Get("Accept"), ", "), manifestTypes) {
			t.Errorf("manifest request: %s %s %v", r.Method, r.URL, r.Header)
		}
		reg.manifest(w, r)
	})
	reg.evil = server(func(w http.ResponseWriter, _ *http.Request) {
		reg.bad.Add(1)
		w.Header().Set("Content-Type", resolveIndex)
		w.Header().Set("Docker-Content-Digest", resolveDigest)
		fmt.Fprint(w, `{"token":"anonymous-token"}`)
	})
	reg.resolver = NewRegistryResolver()
	reg.resolver.endpoints = map[string]registryEndpoint{"ghcr.io": {api.URL, auth.URL + "/token", "test-service"}}
	reg.resolver.client.Transport.(*http.Transport).TLSClientConfig = api.Client().Transport.(*http.Transport).TLSClientConfig
	return reg
}

// refused asserts that a read fails without a digest and without a word to the third host, and says whether the
// registry is to be left alone for it.
func (reg *testRegistry) refused(t *testing.T, unavailable bool) *RegistryUnavailable {
	t.Helper()
	digest, err := reg.resolver.Resolve(t.Context(), resolveRepo, "main")
	var down *RegistryUnavailable
	if digest != "" || err == nil || errors.As(err, &down) != unavailable {
		t.Fatalf("got (%q, %v), want an error, unavailable=%v", digest, err, unavailable)
	}
	if reg.bad.Load() != 0 {
		t.Fatal("the resolver connected to a host that is not the registry's")
	}
	return down
}

// The production table, word for word: a change of it is a change of where the portal connects.
func TestRegistryResolverEndpoints(t *testing.T) {
	want := map[string]registryEndpoint{
		"docker.io": {"https://registry-1.docker.io", "https://auth.docker.io/token", "registry.docker.io"},
		"ghcr.io":   {"https://ghcr.io", "https://ghcr.io/token", "ghcr.io"},
		"quay.io":   {"https://quay.io", "https://quay.io/v2/auth", "quay.io"},
	}
	r := NewRegistryResolver()
	if len(r.endpoints) != len(want) || len(FollowRegistries) != len(want) {
		t.Fatalf("registries: %v, %v", r.endpoints, FollowRegistries)
	}
	for _, host := range FollowRegistries {
		if r.endpoints[host] != want[host] || !(TagSync{}).allowed(host) {
			t.Errorf("%s: %+v, allowed %v", host, r.endpoints[host], (TagSync{}).allowed(host))
		}
	}
	if r.client.Transport.(*http.Transport).Proxy != nil || r.timeout != registryReadTime || r.client.Jar != nil {
		t.Error("the client takes a proxy or cookies, or is not bounded in time")
	}
}

func TestRegistryResolverReadsTheTag(t *testing.T) {
	for _, kind := range manifestTypes {
		reg := newTestRegistry(t)
		reg.manifest = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", kind+"; charset=utf-8")
			w.Header().Set("Docker-Content-Digest", resolveDigest)
		}
		got, err := reg.resolver.Resolve(t.Context(), resolveRepo, "main")
		if err != nil || got != resolveDigest || reg.tokens.Load() != 1 || reg.heads.Load() != 1 || reg.gets.Load() != 0 {
			t.Fatalf("%s: got (%q, %v), %d token, %d HEAD, %d GET", kind, got, err, reg.tokens.Load(), reg.heads.Load(), reg.gets.Load())
		}
	}
	reg := newTestRegistry(t)
	reg.token = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"access_token":"anonymous-token"}`) }
	if got, err := reg.resolver.Resolve(t.Context(), resolveRepo, "main"); err != nil || got != resolveDigest {
		t.Fatalf("access_token: got (%q, %v)", got, err)
	}
}

// With the planner: the pin of a multi-platform tag is the digest of its index, and it stays put although the
// instances report the manifest of their platform.
func TestRegistryResolverPinsTheIndex(t *testing.T) {
	reg := newTestRegistry(t)
	sync := TagSync{Resolver: reg.resolver}
	state := TagFollowState{Image: resolveRepo + ":main", ImageDigest: "sha256:" + strings.Repeat("d", 64), Follow: &ImageFollow{Tag: "main"}}
	pin, err := sync.Reconcile(t.Context(), state)
	if err != nil || pin != resolveRepo+"@"+resolveDigest {
		t.Fatalf("got (%q, %v)", pin, err)
	}
	state.Image = pin
	if again, err := sync.Reconcile(t.Context(), state); err != nil || again != "" {
		t.Fatalf("the platform's digest moved the pin: (%q, %v)", again, err)
	}
}

func TestRegistryResolverWithoutDigestHeader(t *testing.T) {
	body := []byte(`{"schemaVersion":2}`)
	want := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	for name, tc := range map[string]struct {
		header string
		ok     bool
	}{"none": {"", true}, "the same": {want, true}, "another": {resolveDigest, false}, "invalid": {"sha256:bad", false}} {
		t.Run(name, func(t *testing.T) {
			reg := newTestRegistry(t)
			reg.manifest = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", resolveIndex)
				if r.Method == http.MethodGet {
					if tc.header != "" {
						w.Header().Set("Docker-Content-Digest", tc.header)
					}
					_, _ = w.Write(body)
				}
			}
			if !tc.ok {
				reg.refused(t, false)
				return
			}
			if got, err := reg.resolver.Resolve(t.Context(), resolveRepo, "main"); err != nil || got != want || reg.gets.Load() != 1 {
				t.Fatalf("got (%q, %v), %d GET", got, err, reg.gets.Load())
			}
		})
	}
}

func TestRegistryResolverRefusesBeforeConnecting(t *testing.T) {
	reg := newTestRegistry(t)
	evil := strings.TrimPrefix(reg.evil.URL, "https://")
	for _, bad := range [][2]string{
		{"", "main"}, {"ghcr.io", "main"}, {"ghcr.io/", "main"}, {"acme/api", "main"}, {evil + "/acme/api", "main"},
		{"localhost/acme/api", "main"}, {"ghcr.io:443/acme/api", "main"}, {"ghcr.io@" + evil + "/api", "main"},
		{"ghcr.io." + evil + "/api", "main"}, {"https://ghcr.io/acme/api", "main"}, {"ghcr.io/../acme", "main"},
		{"ghcr.io/acme/%2e%2e/api", "main"}, {"ghcr.io/acme/api?x=y", "main"}, {"ghcr.io/acme/api#x", "main"},
		{"ghcr.io/Acme/api", "main"}, {"ghcr.io/acme/api:main", "main"}, {"ghcr.io/acme/api@" + resolveDigest, "main"},
		{"quay.io/acme/api", "main"}, // not in this resolver's table
		{resolveRepo, ""}, {resolveRepo, "../main"}, {resolveRepo, "main/../../x"}, {resolveRepo, "main?x"},
		{resolveRepo, "main@" + resolveDigest}, {resolveRepo, "main\r\nX: y"}, {resolveRepo, strings.Repeat("x", 129)},
	} {
		if got, err := reg.resolver.Resolve(t.Context(), bad[0], bad[1]); err == nil || got != "" {
			t.Errorf("%q %q: got (%q, %v)", bad[0], bad[1], got, err)
		}
	}
	if n := reg.tokens.Load() + reg.heads.Load() + reg.gets.Load() + reg.bad.Load(); n != 0 {
		t.Fatalf("%d connections for references that must be refused", n)
	}
}

func TestRegistryResolverFollowsNoRedirect(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		redirect := func(reg *testRegistry) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", resolveIndex)
				w.Header().Set("Docker-Content-Digest", resolveDigest)
				http.Redirect(w, r, reg.evil.URL+r.URL.RequestURI(), code)
			}
		}
		reg := newTestRegistry(t)
		reg.token = redirect(reg)
		reg.refused(t, false)
		if reg.heads.Load() != 0 {
			t.Fatal("went on without a token")
		}
		reg = newTestRegistry(t)
		reg.manifest = redirect(reg)
		reg.refused(t, false)
	}
}

// A challenge names a realm of the server's choice. The resolver asks the token endpoint it knows and no other.
func TestRegistryResolverIgnoresTheRealm(t *testing.T) {
	challenge := func(reg *testRegistry) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+reg.evil.URL+`/token",service="ghcr.io",scope="repository:acme/api:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}
	reg := newTestRegistry(t)
	reg.manifest = challenge(reg)
	reg.refused(t, false)
	if reg.tokens.Load() != 1 || reg.heads.Load() != 1 {
		t.Fatalf("a challenge was answered: %d tokens, %d reads", reg.tokens.Load(), reg.heads.Load())
	}
	reg = newTestRegistry(t)
	reg.token = challenge(reg)
	reg.refused(t, false)
}

func TestRegistryResolverRefusesOversizeAnswers(t *testing.T) {
	var sent atomic.Int64
	flood := func(w http.ResponseWriter) { // until the client hangs up, or 64 MiB
		chunk := bytes.Repeat([]byte(" "), 64<<10)
		for range 1024 {
			n, err := w.Write(chunk)
			if sent.Add(int64(n)); err != nil {
				return
			}
		}
	}
	reg := newTestRegistry(t)
	reg.token = func(w http.ResponseWriter, _ *http.Request) { flood(w) }
	reg.refused(t, false)
	reg = newTestRegistry(t)
	reg.token = func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"token":"%s"}`, strings.Repeat("x", maxRegistryToken+1))
	}
	reg.refused(t, false)
	reg = newTestRegistry(t)
	reg.manifest = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", resolveIndex)
		if r.Method == http.MethodGet {
			flood(w)
		}
	}
	reg.refused(t, false)
	if sent.Load() > 48<<20 {
		t.Fatalf("read on after the limit: %d bytes were taken", sent.Load())
	}
	reg = newTestRegistry(t)
	reg.manifest = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", resolveIndex)
		w.Header().Set("Docker-Content-Digest", resolveDigest)
		w.Header().Set("X-Fill", strings.Repeat("x", 1<<20))
	}
	reg.refused(t, true)
}

func TestRegistryResolverRefusesBadTokens(t *testing.T) {
	for _, body := range []string{"", "not json", `{}`, `{"token":""}`, `{"token":"a b"}`, `{"token":"a\r\nX-Evil: 1"}`, `{"token":"é"}`, `{"token":7}`, `["x"]`} {
		reg := newTestRegistry(t)
		reg.token = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }
		reg.refused(t, false)
		if reg.heads.Load() != 0 {
			t.Fatalf("%q was used as a token", body)
		}
	}
}

func TestRegistryResolverIsBoundedInTime(t *testing.T) {
	stall := func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
	}
	for name, set := range map[string]func(*testRegistry){
		"token":    func(reg *testRegistry) { reg.token = stall },
		"manifest": func(reg *testRegistry) { reg.manifest = stall },
		"body": func(reg *testRegistry) {
			reg.manifest = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", resolveIndex)
				if r.Method == http.MethodGet {
					fmt.Fprint(w, "{")
					w.(http.Flusher).Flush()
					stall(w, r)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			reg := newTestRegistry(t)
			set(reg)
			reg.resolver.timeout = 500 * time.Millisecond
			began := time.Now()
			reg.refused(t, true)
			if took := time.Since(began); took > 10*time.Second {
				t.Fatalf("took %s", took)
			}
		})
	}
	reg := newTestRegistry(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := reg.resolver.Resolve(ctx, resolveRepo, "main"); err == nil || got != "" || reg.tokens.Load() != 0 {
		t.Fatalf("cancelled: got (%q, %v)", got, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// A manifest that is cut off has no digest, also when the cut looks like the end of the body: the hash of a part names
// an image that does not exist.
func TestRegistryResolverRefusesACutOffManifest(t *testing.T) {
	t.Run("by the time limit", func(t *testing.T) {
		reg := newTestRegistry(t)
		reg.manifest = func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Type", resolveIndex) }
		reg.resolver.timeout = 500 * time.Millisecond
		next := reg.resolver.client.Transport
		reg.resolver.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			res, err := next.RoundTrip(r)
			if err == nil && strings.Contains(r.URL.Path, "/manifests/") && r.Method == http.MethodGet {
				_ = res.Body.Close()
				// The server ends the body cleanly when it sees the client go, which the client may still read.
				res.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{}`), readFunc(func([]byte) (int, error) {
					<-r.Context().Done()
					return 0, io.EOF
				})))
			}
			return res, err
		})
		reg.refused(t, true)
	})
	t.Run("by the server", func(t *testing.T) {
		reg := newTestRegistry(t)
		reg.manifest = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", resolveIndex)
			if r.Method == http.MethodGet {
				fmt.Fprint(w, `{"schemaVersion":2,`)
			}
		}
		reg.refused(t, false)
	})
}

// What is no image manifest has no digest, whatever its header says.
func TestRegistryResolverRefusesOtherContent(t *testing.T) {
	for _, kind := range []string{"", "text/html", "application/json", "application/octet-stream", "/", resolveIndex + "x",
		"application/vnd.docker.distribution.manifest.v1+prettyjws", "application/vnd.oci.image.config.v1+json"} {
		reg := newTestRegistry(t)
		reg.manifest = func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Content-Type"] = []string{kind}
			w.Header().Set("Docker-Content-Digest", resolveDigest)
		}
		reg.refused(t, false)
		if reg.gets.Load() != 0 {
			t.Fatalf("%q was read on", kind)
		}
	}
	for _, digest := range []string{"sha256:bad", "sha512:" + strings.Repeat("a", 128), strings.ToUpper(resolveDigest), resolveDigest + "x"} {
		reg := newTestRegistry(t)
		reg.manifest = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", resolveIndex)
			w.Header().Set("Docker-Content-Digest", digest)
		}
		reg.refused(t, false)
	}
}

func TestRegistryResolverStatus(t *testing.T) {
	for _, tc := range []struct {
		code       int
		retryAfter string
		down       bool
		wait       time.Duration
	}{
		{401, "", false, 0}, {403, "", false, 0}, {404, "60", false, 0}, {204, "", false, 0}, {400, "", false, 0},
		{429, "", true, 0}, {429, "90", true, 90 * time.Second}, {503, "99999999", true, maxRetryAfter}, {500, "-5", true, 0}, {502, "soon", true, 0},
	} {
		answer := func(w http.ResponseWriter, _ *http.Request) {
			if tc.retryAfter != "" {
				w.Header().Set("Retry-After", tc.retryAfter)
			}
			w.WriteHeader(tc.code)
		}
		for _, at := range []string{"token", "manifest"} {
			reg := newTestRegistry(t)
			if at == "token" {
				reg.token = answer
			} else {
				reg.manifest = answer
			}
			if down := reg.refused(t, tc.down); tc.down && down.RetryAfter != tc.wait {
				t.Errorf("%s %d %q: wait %s, want %s", at, tc.code, tc.retryAfter, down.RetryAfter, tc.wait)
			}
		}
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for at, want := range map[time.Duration]time.Duration{time.Minute: time.Minute, -time.Hour: 0, 48 * time.Hour: maxRetryAfter} {
		if got := retryAfter(now.Add(at).Format(http.TimeFormat), now); got != want {
			t.Errorf("a date %s ahead: %s, want %s", at, got, want)
		}
	}
}

// A server on the registry's address without the registry's certificate gets nothing.
func TestRegistryResolverVerifiesTheServer(t *testing.T) {
	reg := newTestRegistry(t)
	reg.resolver.client = NewRegistryResolver().client
	reg.refused(t, true)
	if reg.tokens.Load() != 0 {
		t.Fatal("asked a server it does not trust")
	}
}
