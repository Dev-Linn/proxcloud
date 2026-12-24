// Package registryfront stands in front of the platform's container registry (Zot), in the same pod
// (cmd/sandbox-proxy, registry-front). Every image is <project id>/<name>. The front does what Zot cannot: it holds each
// project's quota byte by byte, keeps free space on the volume, and keeps customers from what the portal owns. It also
// holds the border between projects by itself, from the path and the portal's pass alone: a mistake in Zot is not enough
// for one project to read the images of another.
//
//	GET /token   the login goes to the portal's token service, which answers a pass (5 minutes)
//	/v2/...      the distribution API, to Zot, for what the pass names
//	GET /usage   what each project has on the volume, for the portal
//
// Without a pass everything but /token is the 401 that starts the login.
package registryfront

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// TokenRoute is the portal's token service, below its address.
const TokenRoute = "/api/v1/internal/registry/token"

const (
	// functionsPath and pinPrefix are the portal's: the images of function builds, and the tags that keep the image of
	// a deployment from the clean-up.
	functionsPath = "functions/"
	pinPrefix     = "proxcloud-"

	tokenRequests = 32 // open to the portal at a time

	tokenWait  = 15 * time.Second // for a place among the token requests, and then for the portal
	uploadWait = 10 * time.Minute // for the first walk and a place among the project's writes
)

// stall is how long a client may neither send nor take a byte before its connection ends.
var stall = 2 * time.Minute

// Config is what the front is started with.
type Config struct {
	Host              string            // the registry as clients name it, host[:port]; every pass must be for it
	PortalURL         string            // https://host[:port] of the portal's API
	PassKey           ed25519.PublicKey // verifies the portal's passes
	Zot               string            // http://127.0.0.1:5000
	Storage           string            // Zot's storage directory
	UploadsPerProject int
	Log               *slog.Logger
}

// Front is the handler. Run has to run beside it.
type Front struct {
	Config
	zot       *url.URL
	transport *http.Transport // to Zot
	portal    *http.Client
	asking    chan struct{} // one place for each open token request to the portal
	ledger    *ledger
}

// New checks c and makes the front.
func New(c Config) (*Front, error) {
	zot, err := url.Parse(c.Zot)
	if err != nil || zot.Scheme != "http" || zot.Host == "" {
		return nil, fmt.Errorf("the address of Zot, %q, is not http://host:port", c.Zot)
	}
	// The login goes there. Plain http would show it to the network.
	if u, err := url.Parse(c.PortalURL); err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.User != nil {
		return nil, errors.New("the portal's address is not https://host[:port]")
	}
	if c.Host == "" || strings.ContainsAny(c.Host, "/\" ") {
		return nil, fmt.Errorf("the registry's name %q is not host[:port]", c.Host)
	}
	if len(c.PassKey) != ed25519.PublicKeySize || c.Storage == "" || c.UploadsPerProject < 1 {
		return nil, errors.New("the pass key, the storage directory and the limit of uploads (1 or more) are required")
	}
	return &Front{Config: c, zot: zot,
		transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, DisableCompression: true,
			MaxIdleConnsPerHost: 64, IdleConnTimeout: time.Minute},
		portal: &http.Client{Timeout: tokenWait,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		asking: make(chan struct{}, tokenRequests),
		ledger: newLedger(c.Storage, c.UploadsPerProject, c.Log)}, nil
}

// Run measures the volume until ctx ends. No upload is taken before the first measurement; pulls do not wait for it.
func (f *Front) Run(ctx context.Context) { f.ledger.run(ctx) }

// Ready asks Zot whether it serves.
func (f *Front) Ready(ctx context.Context) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, f.zot.JoinPath("/readyz").String(), nil)
	if err != nil {
		return err
	}
	res, err := f.transport.RoundTrip(r)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the answer of Zot is %d", res.StatusCode)
	}
	return nil
}

// namePart is one part of a repository's name in the distribution specification.
const namePart = `[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*`

const digestPattern = `[a-z0-9]+(?:[+._-][a-z0-9]+)*:[0-9a-fA-F]{32,128}`

// routeRe takes the distribution API apart: name, kind, reference. The last parts name the kind, and a reference has no
// slash, so there is one way to read a path, for Zot as well. Zot's own paths (/v2/_zot, /metrics) do not match.
var routeRe = regexp.MustCompile(`^/v2/((?:` + namePart + `/)*` + namePart + `)/(?:` +
	`(tags)/(list)|(manifests)/([a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}|` + digestPattern + `)|` +
	`(blobs|referrers)/(` + digestPattern + `)|(blobs/uploads)/([a-zA-Z0-9-]{0,64}))$`)

type route struct {
	name, kind, ref string
	action          string // what the pass has to name
}

const (
	kindBase = "/"
	uploads  = "blobs/uploads"

	uploadsDir = ".uploads" // Zot's, in a repository's directory: a file for each open upload, named as in its address
)

// parse answers the route of a request. ok is false for everything that is not the distribution API.
func parse(method, path string) (r route, ok bool) {
	read := method == http.MethodGet || method == http.MethodHead
	switch path {
	case "/v2", "/v2/":
		return route{kind: kindBase}, read
	case "/v2/_catalog":
		return route{action: "pull"}, method == http.MethodGet // the empty name, which only the portal's pass can have
	}
	m := routeRe.FindStringSubmatch(path)
	if m == nil || len(m[1]) > 255 {
		return r, false
	}
	r.name = m[1]
	for i := 2; i < len(m); i += 2 {
		if m[i] != "" {
			r.kind, r.ref = m[i], m[i+1]
		}
	}
	// As Zot reads a method (pkg/api/bearer_auth.go, requestedBearerResourceAction).
	r.action = "pull"
	switch method {
	case http.MethodGet, http.MethodHead:
		ok = r.kind != uploads || r.ref != ""
	case http.MethodPut:
		r.action, ok = "push", r.kind == "manifests" || r.kind == uploads && r.ref != ""
	case http.MethodPatch:
		r.action, ok = "push", r.kind == uploads && r.ref != ""
	case http.MethodPost:
		r.action, ok = "push", r.kind == uploads && r.ref == ""
	case http.MethodDelete:
		r.action, ok = "delete", r.kind == "manifests" || r.kind == uploads && r.ref != ""
	}
	return r, ok
}

func (f *Front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w = steady{w, http.NewResponseController(w)}
	if r.URL.Path == "/token" {
		f.token(w, r)
		return
	}
	rt, known := parse(r.Method, r.URL.Path)
	p, token := readPass(f.PassKey, f.Host, r.Header.Get("Authorization"), time.Now())
	if p == nil {
		f.challenge(w, rt)
		return
	}
	portal := p.Portal.Kind == kindPortal
	switch {
	case r.URL.Path == "/usage" && r.Method == http.MethodGet && portal:
		f.usage(w)
		return
	case r.URL.Path == "/usage":
		f.challenge(w, route{})
		return
	case !known:
		refuse(w, http.StatusNotFound, "UNSUPPORTED", "this registry does not serve this path")
		return
	case rt.kind == kindBase:
		f.forward(w, r, token, nil)
		return
	}
	id, rest, _ := strings.Cut(rt.name, "/")
	if !p.allows(rt.name, rt.action) || (!portal && (id == "" || id != p.Portal.Project)) {
		f.challenge(w, rt)
		return
	}
	if rt.action != "push" {
		f.forward(w, r, token, nil)
		return
	}
	if why := notYours(p, rt, rest); why != "" {
		refuse(w, http.StatusForbidden, "DENIED", why)
		return
	}
	f.upload(w, r, token, rt, p, id)
}

// notYours is why a pass that may push here may not write this all the same: the path or the tag is the portal's, or
// the pass is a build's and names another tag.
func notYours(p *pass, rt route, rest string) string {
	if p.Portal.Kind == kindPortal {
		return ""
	}
	if p.Portal.Kind != kindBuild && strings.HasPrefix(rest+"/", functionsPath) {
		return "images in " + functionsPath + " are written by the platform's builds only"
	}
	if rt.kind != "manifests" {
		return ""
	}
	if (p.Portal.Kind == kindBuild || p.Portal.Tag != "") && rt.ref != p.Portal.Tag {
		return "this login may write one tag only: " + p.Portal.Tag
	}
	if strings.HasPrefix(rt.ref, pinPrefix) && rt.ref != p.Portal.Tag {
		return "tags that begin with " + pinPrefix + " are the platform's: they keep the images of deployments"
	}
	return ""
}

// upload lets a write pass as far as the quota and the volume have room for it. What the portal writes itself (the
// second tag of an image a deployment needs) always passes: it adds no data, and without it the clean-up could take a
// running image.
func (f *Front) upload(w http.ResponseWriter, r *http.Request, token string, rt route, p *pass, id string) {
	if p.Portal.Kind == kindPortal {
		f.forward(w, r, token, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), uploadWait)
	defer cancel()
	select {
	case <-f.ledger.measured:
	case <-ctx.Done():
		busy(w, "the registry has just started and is still counting what is stored, try again")
		return
	}
	free, err := f.ledger.place(ctx, id)
	if err != nil {
		busy(w, "too many uploads of this project are running, try again")
		return
	}
	defer free()
	r = r.WithContext(r.Context()) // a copy: the server looks at its own to see whether the client still sends

	// What it costs is known before anything is sent, but for the length of a body that does not say it.
	var running write
	_, _, share := f.ledger.space()
	floor := runFree
	if (rt.kind == "manifests" || rt.ref == "") && !f.ledger.pushing(id, rt.name) {
		floor = openFree // it begins a push. One that runs may go on: Docker opens an upload for each layer, and one at the end
	}
	length := min(r.ContentLength, 1<<60) // sums of it stay numbers
	switch {
	case rt.kind == uploads && rt.ref == "":
		// One request that opens an upload and brings the layer as well would write a file whose name nobody here knows.
		// So it is an ordinary opening: the specification has the client go on with a PUT.
		r.Body, r.ContentLength, length = http.NoBody, 0, 0
		running.charged = makes(rt.name)
		if share >= openFree { // below it a push has the hour it began with
			running.opens = rt.name
		}
	case rt.kind == "manifests":
		running.charged = makes(rt.name)
	default:
		running.file = filepath.Join(f.Storage, rt.name, uploadsDir, rt.ref)
		if r.Method == http.MethodPut { // the layer goes to a directory that may be new
			running.charged = entryBytes
		}
	}
	if share < floor {
		f.Log.Warn("registry-front: the volume is almost full, a write is refused", "project", id, "free", share)
		refuse(w, http.StatusForbidden, "DENIED", volumeSentence)
		return
	}
	made := running.charged
	running.charged, running.left = made+max(length, 0), max(length, 0)
	quota := p.Portal.QuotaBytes
	switch used, err := f.ledger.begin(id, &running, quota); {
	case errors.Is(err, errBusy):
		busy(w, "another request still writes to this upload, try again")
		return
	case errors.Is(err, errGone): // Zot's answer
		refuse(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return
	case err != nil:
		f.Log.Info("registry-front: quota reached", "project", id, "used", used, "quota", quota, "length", length)
		why := quotaSentence(used, quota)
		if length > 0 && made < quota-used { // there is room, but not for this one
			why = lengthSentence(length, used, quota)
		}
		refuse(w, http.StatusForbidden, "DENIED", why)
		return
	}
	m := &meter{ReadCloser: r.Body, ctl: http.NewResponseController(w), take: func(n int) string {
		if _, _, share := f.ledger.space(); share < runFree {
			f.Log.Warn("registry-front: the volume is full, a running upload is cut", "project", id, "free", share)
			return volumeSentence
		}
		if used, ok := f.ledger.take(id, &running, int64(n), quota); !ok {
			f.Log.Info("registry-front: quota reached, a running upload is cut", "project", id, "used", used, "quota", quota)
			return quotaSentence(used, quota)
		}
		return ""
	}}
	defer func() { f.ledger.end(id, &running, m.answered) }() // also when the client is gone, which is a panic
	r.Body = m
	f.forward(w, r, token, m)
}

// Docker prints the sentence of a 4xx, and of a 5xx the status only, so a full volume is not a 507.
const volumeSentence = "the registry's storage is almost full: nothing can be pushed until its operator makes room or the hourly clean-up does. Images can be pulled"

const deleteSentence = " GiB, running uploads included. Delete images; space of deleted images and broken uploads comes back within about an hour"

func quotaSentence(used, quota int64) string {
	return "registry quota reached: " + inGiB(used) + " of " + strings.TrimSuffix(inGiB(quota), ".0") + deleteSentence
}

// lengthSentence is for an upload that says how long it is. It begins as quotaSentence does: builds look for that.
func lengthSentence(length, used, quota int64) string {
	size := inGiB(length) + " GiB"
	if length < 1<<30 {
		size = strconv.FormatInt((length+1<<20-1)>>20, 10) + " MiB"
	}
	return "registry quota reached: an upload of " + size + " does not fit beside " + inGiB(used) + " of " +
		strings.TrimSuffix(inGiB(quota), ".0") + deleteSentence
}

func inGiB(n int64) string { return strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) }

// meter is the body of an upload on its way to Zot. A byte that is refused is not passed on, so Zot never finishes that
// upload.
type meter struct {
	io.ReadCloser
	ctl     *http.ResponseController
	take    func(n int) string // counts n bytes, or says why not
	refused atomic.Pointer[string]

	answered bool // by Zot, in whatever way
}

var errRefused = errors.New("upload refused")

func (m *meter) Read(b []byte) (int, error) {
	_ = m.ctl.SetReadDeadline(time.Now().Add(stall)) // a client that hangs would hold the project's place
	n, err := m.ReadCloser.Read(b)
	if n > 0 {
		if why := m.take(n); why != "" {
			m.refused.Store(&why)
			return 0, errRefused
		}
	}
	if err != nil { // Zot may work on a large layer for longer than a client may stall
		_ = m.ctl.SetReadDeadline(time.Time{})
	}
	return n, err
}

// steady ends the answer to a client that takes no byte of it for the stall time.
type steady struct {
	http.ResponseWriter
	ctl *http.ResponseController
}

func (s steady) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s steady) WriteHeader(code int) {
	_ = s.ctl.SetWriteDeadline(time.Now().Add(stall))
	s.ResponseWriter.WriteHeader(code)
}

func (s steady) Write(b []byte) (int, error) {
	_ = s.ctl.SetWriteDeadline(time.Now().Add(stall))
	return s.ResponseWriter.Write(b)
}

// query is what a client may say behind the question mark. `mount` and `from` are left out: the upload is an ordinary
// one, and Zot is never asked for another repository's layer. So is `tag`, with which Zot 2.1.24 takes tags beside a
// digest: only the tag in the path is checked. A POST has no `digest` either (upload has the reason).
var query = []string{"digest", "digest-algorithm", "n", "last", "artifactType"}

// forward hands the request to Zot: the path that was read, the queries above, and the pass that was checked.
func (f *Front) forward(w http.ResponseWriter, r *http.Request, token string, m *meter) {
	(&httputil.ReverseProxy{Transport: f.transport, Rewrite: func(pr *httputil.ProxyRequest) {
		in, out := pr.In.URL.Query(), url.Values{}
		for _, k := range query {
			if in.Has(k) && (k != "digest" || pr.In.Method != http.MethodPost) {
				out.Set(k, in.Get(k))
			}
		}
		pr.Out.URL = &url.URL{Scheme: f.zot.Scheme, Host: f.zot.Host, Path: pr.In.URL.Path, RawQuery: out.Encode()}
		pr.Out.Host = f.Host
		pr.Out.Header.Set("Authorization", "Bearer "+token)
		pr.Out.Header.Del("Cookie")
	}, ModifyResponse: func(*http.Response) error {
		if m != nil {
			m.answered = true
		}
		return nil
	}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
		if m != nil {
			if why := m.refused.Load(); why != nil {
				refuse(w, http.StatusForbidden, "DENIED", *why)
				return
			}
		}
		if r.Context().Err() == nil {
			f.Log.Error("registry-front: Zot did not answer", "method", r.Method, "path", r.URL.Path, "err", err)
		}
		refuse(w, http.StatusBadGateway, "UNKNOWN", "the registry does not answer, try again")
	}, ErrorLog: slog.NewLogLogger(f.Log.Handler(), slog.LevelDebug)}).ServeHTTP(w, r)
}

func (f *Front) usage(w http.ResponseWriter) {
	u, ok := f.ledger.usage()
	if !ok {
		busy(w, "nothing is measured yet, try again")
		return
	}
	answer(w, http.StatusOK, u)
}

// ---- logins ------------------------------------------------------------------------------------

const badLogin = "unknown, revoked or expired registry token"

var (
	tokenRe    = regexp.MustCompile(`^pcr_[0-9a-f]{40}$`)
	functionRe = regexp.MustCompile(`^fn\.fn-[0-9a-f]{16}$`)
	derivedRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// token hands a login to the portal and its answer back. The portal decides alone. Here a login that can be none is
// refused before anybody is asked, and at most tokenRequests are open to the portal at once: the others wait. Nothing
// counts per client address: one address often stands for a whole network, and a limit on it would lock its other users
// out.
func (f *Front) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet { // containerd asks with POST first and falls back
		w.Header().Set("Allow", http.MethodGet)
		refuse(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "ask with GET")
		return
	}
	user, secret, _ := r.BasicAuth()
	if !tokenRe.MatchString(secret) && !(functionRe.MatchString(user) && derivedRe.MatchString(secret)) {
		w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		refuse(w, http.StatusUnauthorized, "UNAUTHORIZED", badLogin)
		return
	}
	const down = "the registry's token service is not available, try again"
	ctx, cancel := context.WithTimeout(r.Context(), tokenWait)
	defer cancel()
	select {
	case f.asking <- struct{}{}:
		defer func() { <-f.asking }()
	case <-ctx.Done():
		busy(w, down)
		return
	}
	q := url.Values{"service": {f.Host}, "scope": r.URL.Query()["scope"]}
	ask, err := http.NewRequestWithContext(r.Context(), http.MethodGet, strings.TrimSuffix(f.PortalURL, "/")+TokenRoute+"?"+q.Encode(), nil)
	if err != nil {
		busy(w, down)
		return
	}
	ask.SetBasicAuth(user, secret)
	res, err := f.portal.Do(ask)
	if err != nil {
		if r.Context().Err() == nil {
			f.Log.Error("registry-front: the portal did not answer", "err", err)
		}
		busy(w, down)
		return
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	switch res.StatusCode {
	case http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		if err != nil || !json.Valid(body) {
			break
		}
		if v := res.Header.Get("WWW-Authenticate"); v != "" {
			w.Header().Set("WWW-Authenticate", v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, bytes.NewReader(body))
		return
	}
	f.Log.Error("registry-front: the portal's token service failed", "status", res.StatusCode, "err", err)
	busy(w, down)
}

// challenge is the 401 that sends a client to /token, with the scope it needs when the path names a repository.
func (f *Front) challenge(w http.ResponseWriter, rt route) {
	v := fmt.Sprintf(`Bearer realm="https://%s/token",service="%s"`, f.Host, f.Host)
	if rt.name != "" {
		actions := rt.action
		if actions == "push" {
			actions = "pull,push"
		}
		v += fmt.Sprintf(`,scope="repository:%s:%s"`, rt.name, actions)
	}
	w.Header().Set("WWW-Authenticate", v)
	refuse(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
}

// refuse answers an error in the form of the distribution API.
func refuse(w http.ResponseWriter, status int, code, message string) {
	answer(w, status, map[string]any{"errors": []any{map[string]any{"code": code, "message": message}}})
}

// busy is a 503 that a client may try again.
func busy(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", "5")
	refuse(w, http.StatusServiceUnavailable, "UNAVAILABLE", message)
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
