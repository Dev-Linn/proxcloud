package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// echo answers how many body bytes it could read, or 400 when the read failed.
var echo = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	n, err := io.Copy(io.Discard, r.Body)
	if err != nil {
		http.Error(w, "read failed", http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Read", strconv.FormatInt(n, 10))
})

func send(h http.Handler, method, path string, size int, chunked bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(strings.Repeat("x", size)))
	if chunked {
		r.ContentLength = -1
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// A body over the cap is refused with 413 before any handler (or the signature check) reads it; one that does not
// say its length is cut off at the cap. Routes that take large bodies keep their own bound.
func TestBodyLimit(t *testing.T) {
	const cap = 1 << 10
	h := bodyLimit(cap)(echo)
	for _, c := range []struct {
		name    string
		method  string
		path    string
		size    int
		chunked bool
		status  int
		read    string
	}{
		{"at the cap", "POST", "/api/v1/project/p1/cloud", cap, false, 200, "1024"},
		{"over the cap", "POST", "/api/v1/project/p1/cloud", cap + 1, false, 413, ""},
		{"over the cap, no length announced", "POST", "/api/v1/project/p1/cloud", cap + 1, true, 400, ""},
		{"under the cap, no length announced", "POST", "/api/v1/project/p1/cloud", cap - 1, true, 200, "1023"},
		{"any other route, any method", "PUT", "/e2b/sandboxes/s1/network", cap + 1, false, 413, ""},
		{"a bucket object is streamed", "POST", "/api/v1/project/p1/cloud/r1/upload-bucket-file", 64 * cap, false, 200, "65536"},
		{"a bucket object without a length reaches its handler", "POST", "/api/v1/project/p1/cloud/r1/upload-bucket-file", 64 * cap, true, 200, "65536"},
		{"a template build context", "PUT", "/e2b/templates/t1/files/abc/upload", 64 * cap, false, 200, "65536"},
		{"the same path with another method is no upload", "POST", "/e2b/templates/t1/files/abc/upload", 64 * cap, false, 413, ""},
		{"a bank transfer's proof has its handler's cap", "POST", "/api/v1/payment/bp1/bank-transfers/t1/submit", 64 * cap, false, 200, "65536"},
		{"the operator API has the operator cap", "POST", "/api/v1/admin/pdf-template", 64 * cap, false, 200, "65536"},
		{"the admin API has the operator cap", "PUT", "/admin-api/v1/external-service/x", 64 * cap, false, 200, "65536"},
		{"over the operator cap", "POST", "/api/v1/admin/pdf-template", operatorBodyBytes + 1, false, 413, ""},
		{"a path that only looks like the operator API", "POST", "/api/v1/administrator", cap + 1, false, 413, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := send(h, c.method, c.path, c.size, c.chunked)
			if w.Code != c.status || w.Header().Get("X-Read") != c.read {
				t.Fatalf("status %d read %q, want %d %q: %s", w.Code, w.Header().Get("X-Read"), c.status, c.read, w.Body.String())
			}
		})
	}
	t.Run("no cap configured", func(t *testing.T) {
		if w := send(bodyLimit(0)(echo), "POST", "/api/v1/project/p1/cloud", 64*cap, false); w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	})
	t.Run("the operator cap is never under the configured one", func(t *testing.T) {
		if got := bodyLimitFor("POST", "/api/v1/admin/x", 64<<20); got != 64<<20 {
			t.Fatalf("limit = %d", got)
		}
	})
	t.Run("a request without a body", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/project/p1/cloud", nil))
		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	})
}

func as(sub string, r *http.Request) *http.Request {
	return r.WithContext(httpx.WithRC(context.Background(), &httpx.RequestContext{Sub: sub, Issuer: "iss"}))
}

// One principal's mutating requests are held to its bucket; reads, other principals and callers nobody identified
// are not.
func TestWriteRateLimit(t *testing.T) {
	now := time.Unix(1764554400, 0)
	l := newWriteLimiter(60, 3) // one a second, three at once
	l.now = func() time.Time { return now }
	h := writeRateLimit(l)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	do := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	post := func(sub string) *httptest.ResponseRecorder {
		return do(as(sub, httptest.NewRequest("POST", "/api/v1/project/p1/cloud", nil)))
	}
	for i := range 3 {
		if w := post("alice"); w.Code != 200 {
			t.Fatalf("request %d of the burst: %d", i+1, w.Code)
		}
	}
	w := post("alice")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "try again in 1 s") {
		t.Fatalf("the request past the burst: %d, Retry-After %q, %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
	if w := post("bob"); w.Code != 200 {
		t.Fatalf("another principal shares the bucket: %d", w.Code)
	}
	if w := do(as("alice", httptest.NewRequest("GET", "/api/v1/project/p1/cloud", nil))); w.Code != 200 {
		t.Fatalf("a read was limited: %d", w.Code)
	}
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if w := do(as("alice", httptest.NewRequest(m, "/api/v1/project/p1/cloud/r1", nil))); w.Code != http.StatusTooManyRequests {
			t.Fatalf("%s was not limited: %d", m, w.Code)
		}
	}
	for range 10 { // nobody identified: never limited here
		if w := do(httptest.NewRequest("POST", "/api/v1/project-invites/accept/x", nil)); w.Code != 200 {
			t.Fatalf("an anonymous request was limited: %d", w.Code)
		}
	}
	now = now.Add(2 * time.Second) // two tokens back
	if a, b, c := post("alice"), post("alice"), post("alice"); a.Code != 200 || b.Code != 200 || c.Code != http.StatusTooManyRequests {
		t.Fatalf("after 2 s: %d %d %d, want 200 200 429", a.Code, b.Code, c.Code)
	}
	// The sandbox API has its own gate and quotas: its keys are not limited here.
	for range 10 {
		r := httptest.NewRequest("POST", "/e2b/sandboxes/s1/timeout", nil)
		r.Header.Set("X-API-Key", "e2b_k1")
		if w := do(r); w.Code != 200 {
			t.Fatalf("a sandbox API request was limited: %d", w.Code)
		}
	}
	// Buckets nobody uses are forgotten.
	now = now.Add(time.Hour)
	post("carol")
	if n := len(l.buckets); n != 1 {
		t.Fatalf("%d buckets kept after an hour, want carol's", n)
	}
}

// A call of the MCP endpoint is no write of its own: the tool call it carries goes through the router again and is
// counted there as the request it is. The resource list is a POST that is a read for its caller. Neither takes a
// token; a write still does, and its 429 names the seconds.
func TestMCPCallsAreNotCountedAsWrites(t *testing.T) {
	now := time.Unix(1764554400, 0)
	l := newWriteLimiter(60, 1) // one a second, one at once
	l.now = func() time.Time { return now }
	h := writeRateLimit(l)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	do := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, as("alice", httptest.NewRequest(method, target, nil)))
		return w
	}
	for _, target := range []string{"/mcp", "/mcp", "/mcp/", "/api/v1/project/p1/resource?type=SERVER", "/api/v1/project/p1/resource"} {
		if w := do("POST", target); w.Code != 200 {
			t.Fatalf("POST %s took a token of the write limit: %d %s", target, w.Code, w.Body)
		}
	}
	if w := do("POST", "/api/v1/project/p1/cloud"); w.Code != 200 {
		t.Fatalf("the first write: %d %s", w.Code, w.Body)
	}
	w := do("POST", "/api/v1/project/p1/cloud")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "try again in 1 s") {
		t.Fatalf("the second write: %d, Retry-After %q, %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
	// Those two routes and nothing that looks like them. The last two are spelled with an escape: the router
	// matches the path as it was sent, so they are not the list or the MCP endpoint there either.
	for _, c := range [][2]string{
		{"POST", "/mcpx"},
		{"POST", "/api/v1/mcp"},
		{"POST", "/api/v1/project/p1/resource/r1"},
		{"POST", "/api/v1/project/p1/cloud/r1/resource"},
		{"POST", "/admin-api/v1/project/p1/resource"},
		{"PUT", "/api/v1/project/p1/resource"},
		{"DELETE", "/api/v1/project/p1/resource"},
		{"POST", "/api/v1/project/p1/resourc%65"},
		{"POST", "/%6Dcp"},
	} {
		if w := do(c[0], c[1]); w.Code != http.StatusTooManyRequests {
			t.Errorf("%s %s was not counted as a write: %d", c[0], c[1], w.Code)
		}
	}
}

// A 413 or 429 under /admin-api/v1 answers in the Admin API's error shape; the customer API keeps its own.
func TestLimitErrorsUseTheAdminAPIEnvelope(t *testing.T) {
	admin413 := `{"error":{"code":"PAYLOAD_TOO_LARGE","message":"The request body is too large: at most ` +
		strconv.FormatInt(operatorBodyBytes, 10) + ` bytes are accepted here"}}` + "\n"
	w := send(bodyLimit(1<<10)(echo), "POST", "/admin-api/v1/users", operatorBodyBytes+1, false)
	if w.Code != http.StatusRequestEntityTooLarge || w.Body.String() != admin413 {
		t.Errorf("admin 413: %d %s, want 413 %s", w.Code, w.Body, admin413)
	}
	if w := send(bodyLimit(1<<10)(echo), "POST", "/api/v1/project/p1/cloud", 1<<10+1, false); w.Code != 413 || !strings.Contains(w.Body.String(), `"errors"`) {
		t.Errorf("customer 413: %d %s, want the customer envelope", w.Code, w.Body)
	}
	now := time.Unix(1764554400, 0)
	l := newWriteLimiter(60, 1)
	l.now = func() time.Time { return now }
	h := writeRateLimit(l)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	adminReq := func() *httptest.ResponseRecorder {
		r := as("alice", httptest.NewRequest("POST", "/admin-api/v1/users", nil))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	adminReq()
	w = adminReq()
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" ||
		w.Body.String() != `{"error":{"code":"TOO_MANY_REQUESTS","message":"Too many requests: slow down and try again in 1 s"}}`+"\n" {
		t.Errorf("admin 429: %d %s, want the Admin API envelope", w.Code, w.Body)
	}
	cust := as("bob", httptest.NewRequest("POST", "/api/v1/project/p1/cloud", nil))
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, cust)
	cust = as("bob", httptest.NewRequest("POST", "/api/v1/project/p1/cloud", nil))
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, cust)
	if w2.Code != http.StatusTooManyRequests || !strings.Contains(w2.Body.String(), `"errors"`) {
		t.Errorf("customer 429: %d %s, want the customer envelope", w2.Code, w2.Body)
	}
}
