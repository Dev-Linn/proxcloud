package server

// limits.go — what the public API takes from one caller: how large a request body may be, and how many mutating
// requests one principal may send. Both are per replica and in memory.

import (
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/auth"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Limits configures AppRouter's request limits. The zero value limits nothing.
type Limits struct {
	// MaxBodyBytes caps a request body on every route bodyLimits does not name. 0 = no cap.
	MaxBodyBytes int64
	// WriteRatePerMinute and WriteBurst are one principal's token bucket for POST, PUT, PATCH and DELETE.
	// WriteRatePerMinute 0 = no limit.
	WriteRatePerMinute int
	WriteBurst         int
}

// operatorBodyBytes is the cap on the operator surfaces: an operator uploads documents a tenant never sends (a
// provider's kubeconfig and CA bundle, an invoice template with its images).
const operatorBodyBytes = 16 << 20

// bodyLimits are the routes whose bodies are not held to Limits.MaxBodyBytes, first match wins. limit 0 leaves the
// body to the handler, which streams it or has its own, larger cap. Every route that reads more than the default has
// to be here: the cap is applied before the router knows the handler.
var bodyLimits = []struct {
	method string
	path   *regexp.Regexp
	limit  int64
}{
	// A bucket object is streamed to the object store with its Content-Length; the bucket's quota is its bound.
	{http.MethodPost, regexp.MustCompile(`^/api/v1/project/[^/]+/cloud/[^/]+/upload-bucket-file$`), 0},
	// A template build context: the handler's own cap (2 GiB) and the project's context budget.
	{http.MethodPut, regexp.MustCompile(`^/e2b/templates/[^/]+/files/[^/]+/upload$`), 0},
	// A bank transfer's proof file, base64 in JSON: the handler caps it at 3 MiB and answers 413 itself.
	{http.MethodPost, regexp.MustCompile(`^/api/v1/payment/[^/]+/bank-transfers/[^/]+/submit$`), 0},
	// The operator surfaces.
	{"", regexp.MustCompile(`^/(api/v1/admin|admin-api/v1)/`), operatorBodyBytes},
}

// bodyLimitFor is the cap for one request: -1 = none.
func bodyLimitFor(method, path string, def int64) int64 {
	for _, l := range bodyLimits {
		if (l.method == "" || l.method == method) && l.path.MatchString(path) {
			if l.limit == 0 {
				return -1
			}
			if def <= 0 {
				return -1
			}
			return max(l.limit, def)
		}
	}
	if def <= 0 {
		return -1
	}
	return def
}

// bodyLimit refuses a body that announces more than its route's cap with 413, and cuts off one that sends more than
// it announced (or announced nothing): the handler's read then fails, as http.MaxBytesReader has it. It runs before
// authentication, which reads the whole body of a signed request.
// adminAPIPath is the public Admin API, whose errors use {"error":{code,message}} rather than the customer envelope.
func adminAPIPath(path string) bool {
	return path == "/admin-api/v1" || strings.HasPrefix(path, "/admin-api/v1/")
}

// writeLimitError writes a 413 or 429 in the envelope of the surface the request came in on.
func writeLimitError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	if adminAPIPath(r.URL.Path) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": msg}})
		return
	}
	httpx.Err(w, status, status, msg)
}

func bodyLimit(def int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limit := bodyLimitFor(r.Method, r.URL.Path, def)
			if limit < 0 || r.Body == nil || r.Body == http.NoBody {
				next.ServeHTTP(w, r)
				return
			}
			if r.ContentLength > limit {
				writeLimitError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE",
					"The request body is too large: at most "+strconv.FormatInt(limit, 10)+" bytes are accepted here")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

// bucket is one principal's token bucket.
type bucket struct {
	tokens float64
	last   time.Time
}

// writeLimiter is a token bucket per principal for mutating requests. It is per replica: with N replicas a principal
// gets up to N times the rate, which is what "generous" already assumes. Its purpose is to stop one runaway script
// from taking the API and the Proxmox cluster behind it away from everyone else, not to meter anything.
type writeLimiter struct {
	mu      sync.Mutex
	rate    float64 // tokens a second
	burst   float64
	buckets map[string]*bucket
	now     func() time.Time
	swept   time.Time
}

func newWriteLimiter(perMinute, burst int) *writeLimiter {
	if burst <= 0 {
		burst = max(perMinute, 1)
	}
	return &writeLimiter{rate: float64(perMinute) / 60, burst: float64(burst), buckets: map[string]*bucket{}, now: time.Now}
}

// allow takes one token of key's bucket. When there is none it answers how long until there is one.
func (l *writeLimiter) allow(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	// A bucket nobody used for as long as it takes to fill is a full one: forget it. Once a minute at most.
	if now.Sub(l.swept) > time.Minute {
		idle := time.Duration(l.burst/l.rate*float64(time.Second)) + time.Minute
		for k, b := range l.buckets {
			if now.Sub(b.last) > idle {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

// principalKey names who sends the request, "" when the gate identified nobody: the authenticated subject or admin
// key. A request without one is not limited here. Behind an ingress every anonymous caller has the same address,
// and one bucket for all of them would let one caller lock out the rest (payment callbacks and invite links among
// them). The sandbox API (/e2b, its own X-API-Key gate) is left out too: an SDK keeps hundreds of sandboxes alive
// with a write each every few seconds, and that surface has its own quotas and abuse pass.
func principalKey(r *http.Request) string {
	if rc := httpx.RC(r.Context()); rc != nil {
		if rc.SigV4KeyID != "" {
			return "k:" + rc.SigV4KeyID
		}
		if rc.Sub != "" {
			return "u:" + rc.Issuer + "|" + rc.Sub
		}
	}
	return ""
}

// countedWrite reports whether r takes a token of its principal's bucket: a mutating request, except two that are
// no write of their own. The MCP endpoint carries a tool call, which its handler sends through this router again
// as the REST request it is: that request is counted, so a tool that reads takes nothing and a tool that writes
// takes one token, not two. The resource list is a POST because its filters are a body. It changes nothing of the
// caller's, but it is not free: for the types KUBERNETES_CLUSTER, DATABASE_CLUSTER and SANDBOX every call reads the
// cluster and brings the project's cached rows up to date before it answers, and since the list left this limit
// nothing bounds that refresh. Every other POST takes a token, also one that only reads (the action routes and the
// operator's connection tests): TestMCPToolCallsPassTheWriteLimit names those tools. The path is the one the router
// matches on, the escaped one when the URL has it, so no request is one route here and another one there.
func countedWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	path := r.URL.Path
	if r.URL.RawPath != "" {
		path = r.URL.RawPath
	}
	if path == "/mcp" || strings.HasPrefix(path, "/mcp/") {
		return false
	}
	return r.Method != http.MethodPost || !auth.ReadOnlyPost(path)
}

// writeRateLimit answers 429 with Retry-After to a principal that sends mutating requests faster than its bucket
// refills. A GET is never limited; countedWrite says which other requests are not. It runs after authentication.
func writeRateLimit(l *writeLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if countedWrite(r) {
				if key := principalKey(r); key != "" {
					if ok, wait := l.allow(key); !ok {
						// Also in the message: an MCP tool call passes on the text of an answer, not its headers.
						secs := strconv.Itoa(int(math.Ceil(wait.Seconds())))
						w.Header().Set("Retry-After", secs)
						writeLimitError(w, r, http.StatusTooManyRequests, "TOO_MANY_REQUESTS",
							"Too many requests: slow down and try again in "+secs+" s")
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
