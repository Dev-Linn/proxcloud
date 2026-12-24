package registryfront

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	projA = "aaaaaaaaaaaaaaaaaaaaaaaa"
	projB = "bbbbbbbbbbbbbbbbbbbbbbbb"
	host  = "registry.example.org"
	mib   = 1 << 20
)

var digest = "sha256:" + strings.Repeat("0", 64)

// standIn is a registry that allows everybody everything. It keeps uploads where Zot does, and what it was asked.
type standIn struct {
	root string
	mu   sync.Mutex
	got  []string
	n    int
}

func (s *standIn) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := s.got
	s.got = nil
	return got
}

// repository makes what Zot makes for a repository.
func (s *standIn) repository(name string) {
	repo := filepath.Join(s.root, name)
	_ = os.MkdirAll(filepath.Join(repo, ".uploads"), 0o755)
	_ = os.MkdirAll(filepath.Join(repo, "blobs", "sha256"), 0o755)
	for _, f := range []string{"oci-layout", "index.json"} {
		_ = os.WriteFile(filepath.Join(repo, f), nil, 0o644)
	}
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.got = append(s.got, r.Method+" "+r.URL.RequestURI())
	s.n++
	id := fmt.Sprint("u", s.n)
	s.mu.Unlock()
	name, last, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/blobs/uploads/")
	if !ok {
		if r.Method != http.MethodPut {
			return
		}
		// As Zot: the repository first, whatever the manifest is, and the manifest once all of it is there.
		b, err := io.ReadAll(r.Body)
		name, _, _ = strings.Cut(name, "/manifests/")
		s.repository(name)
		if err != nil || string(b) == "{}bad" {
			http.Error(w, "no manifest", http.StatusBadRequest)
			return
		}
		_ = os.WriteFile(filepath.Join(s.root, name, "blobs", "sha256", id), b, 0o644)
		w.WriteHeader(http.StatusCreated)
		return
	}
	repo := filepath.Join(s.root, name)
	if last == "" || r.ContentLength != 0 || r.Method == http.MethodPatch { // as Zot: also for an upload it does not know
		s.repository(name)
	}
	flags := os.O_APPEND | os.O_WRONLY
	if last == "" {
		last, flags = id, flags|os.O_CREATE
	}
	file := filepath.Join(repo, ".uploads", last)
	f, err := os.OpenFile(file, flags, 0o644)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	_, err = io.Copy(f, r.Body)
	_ = f.Close()
	if err != nil {
		http.Error(w, "broken body", http.StatusInternalServerError)
		return
	}
	if r.Method == http.MethodPut {
		_ = os.MkdirAll(filepath.Join(repo, "blobs", "sha256"), 0o755)
		_ = os.Rename(file, filepath.Join(repo, "blobs", "sha256", last))
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.Header().Set("Location", "/v2/"+name+"/blobs/uploads/"+last)
	w.WriteHeader(http.StatusAccepted)
}

type rig struct {
	t      *testing.T
	key    ed25519.PrivateKey
	front  *Front
	url    string
	behind *standIn
}

// newRig starts a front over dir with the stand-in behind it. The first walk is the test's to make.
func newRig(t *testing.T, dir string, portal http.Handler) *rig {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(nil)
	r := &rig{t: t, key: key, behind: &standIn{root: dir}}
	zot := httptest.NewServer(r.behind)
	t.Cleanup(zot.Close)
	if portal == nil {
		portal = http.NotFoundHandler()
	}
	api := httptest.NewTLSServer(portal)
	t.Cleanup(api.Close)
	f, err := New(Config{Host: host, PortalURL: api.URL, PassKey: pub, Zot: zot.URL, Storage: dir, UploadsPerProject: 8, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	f.portal.Transport = api.Client().Transport
	f.ledger.space = func() (int64, int64, float64) { return 100, 50, 0.5 }
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	r.front, r.url = f, s.URL
	return r
}

func (r *rig) walk() {
	r.t.Helper()
	if err := r.front.ledger.walk(); err != nil {
		r.t.Fatal(err)
	}
}

type claims map[string]any

// grant is one entry of a pass: "name:action,action".
func grant(entries ...string) (out []any) {
	for _, e := range entries {
		name, actions, _ := strings.Cut(e, ":")
		out = append(out, map[string]any{"type": "repository", "name": name, "actions": strings.Split(actions, ",")})
	}
	return out
}

func portalClaim(kind, project, tag string, quota int64) map[string]any {
	return map[string]any{"kind": kind, "project": project, "tag": tag, "quotaBytes": quota}
}

func signWith(key ed25519.PrivateKey, header string, c claims) string {
	all := claims{"iss": "proxcloud", "aud": host, "exp": time.Now().Add(time.Minute).Unix()}
	for k, v := range c {
		all[k] = v
	}
	b, _ := json.Marshal(all)
	b64 := base64.RawURLEncoding.EncodeToString
	s := b64([]byte(header)) + "." + b64(b)
	return s + "." + b64(ed25519.Sign(key, []byte(s)))
}

const eddsa = `{"alg":"EdDSA","typ":"JWT"}`

func (r *rig) sign(c claims) string { return signWith(r.key, eddsa, c) }

// user is a customer's pass for one repository.
func (r *rig) user(project, entry string, quota int64) string {
	return r.sign(claims{"access": grant(entry), "proxcloud": portalClaim("user", project, "", quota)})
}

func (r *rig) do(method, path, pass string, body io.Reader) (*http.Response, string) {
	r.t.Helper()
	q, err := http.NewRequest(method, r.url+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	if pass != "" {
		q.Header.Set("Authorization", "Bearer "+pass)
	}
	res, err := http.DefaultTransport.RoundTrip(q)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return res, string(b)
}

// open opens an upload in <project>/app and answers its address.
func (r *rig) open(project, pass string) string {
	r.t.Helper()
	res, body := r.do("POST", "/v2/"+project+"/app/blobs/uploads/", pass, nil)
	if res.StatusCode != http.StatusAccepted {
		r.t.Fatalf("opening an upload: %d %s", res.StatusCode, body)
	}
	return res.Header.Get("Location")
}

// push uploads n bytes as docker does: POST, PATCH without a length, PUT. It answers the first status that is no success.
func (r *rig) push(project, pass string, n int, finish bool) (int, string) {
	r.t.Helper()
	res, body := r.do("POST", "/v2/"+project+"/app/blobs/uploads/", pass, nil)
	if res.StatusCode != http.StatusAccepted {
		return res.StatusCode, body
	}
	at := res.Header.Get("Location")
	res, body = r.do("PATCH", at, pass, io.MultiReader(bytes.NewReader(make([]byte, n)))) // a MultiReader has no length
	if res.StatusCode != http.StatusAccepted || !finish {
		return res.StatusCode, body
	}
	res, body = r.do("PUT", at+"?digest="+digest, pass, nil)
	return res.StatusCode, body
}

// counted is what counts against a project's quota.
func (r *rig) counted(project string) int64 {
	r.front.ledger.mu.Lock()
	defer r.front.ledger.mu.Unlock()
	return r.front.ledger.of(project).admitted()
}

// volume is what the files of a project cost now, counted as the quota counts them.
func (r *rig) volume(project string) int64 {
	r.t.Helper()
	m, err := measure(r.front.Storage)
	if err != nil {
		r.t.Fatal(err)
	}
	return m[project].bytes + m[project].entries*entryBytes
}

// eventually waits until ok holds.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

// onDisk is what a project has on the volume.
func (r *rig) onDisk(project string) int64 {
	r.t.Helper()
	m, err := measure(r.front.Storage)
	if err != nil {
		r.t.Fatal(err)
	}
	return m[project].bytes
}

// The border between projects, with a registry behind the front that would allow everything: what the pass does not name
// never reaches it, and what does reach it is an ordinary request.
func TestBorder(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	a := r.user(projA, projA+"/app:pull,push", 1<<30)
	portal := portalClaim("portal", "", "", 0)
	list := r.sign(claims{"access": grant(":pull"), "proxcloud": portal})
	_, other, _ := ed25519.GenerateKey(nil)
	good := claims{"access": grant(projA + "/app:pull"), "proxcloud": portalClaim("user", projA, "", 1)}
	with := func(k string, v any) claims {
		c := claims{k: v}
		for k, v := range good {
			if _, set := c[k]; !set {
				c[k] = v
			}
		}
		return c
	}
	app, foreign := "/v2/"+projA+"/app", "/v2/"+projB+"/app"
	for _, c := range []struct {
		name, method, path, pass string
		status                   int
		behind                   string // what the registry was asked, "" = nothing
	}{
		{"own image", "GET", app + "/manifests/v1", a, 200, "GET " + app + "/manifests/v1"},
		{"own layer", "HEAD", app + "/blobs/" + digest, a, 200, "HEAD " + app + "/blobs/" + digest},
		{"own tags", "GET", app + "/tags/list?n=5&last=v1&x=1", a, 200, "GET " + app + "/tags/list?last=v1&n=5"},
		{"own referrers", "GET", app + "/referrers/" + digest, a, 200, "GET " + app + "/referrers/" + digest},
		{"an encoded digest", "GET", app + "/blobs/sha256%3A" + digest[7:], a, 200, "GET " + app + "/blobs/" + digest},
		{"docker login", "GET", "/v2/", a, 200, "GET /v2/"},

		{"another project's image", "GET", foreign + "/manifests/v1", a, 401, ""},
		{"another project's layer", "GET", foreign + "/blobs/" + digest, a, 401, ""},
		{"another project's tags", "GET", foreign + "/tags/list", a, 401, ""},
		{"a push there", "POST", foreign + "/blobs/uploads/", a, 401, ""},
		{"a manifest there", "PUT", foreign + "/manifests/v1", a, 401, ""},
		{"a delete there", "DELETE", foreign + "/manifests/v1", a, 401, ""},
		{"another repository of its own", "GET", "/v2/" + projA + "/other/manifests/v1", a, 401, ""},
		{"a delete of its own", "DELETE", app + "/manifests/v1", a, 401, ""},
		{"push with a pull pass", "POST", app + "/blobs/uploads/", r.user(projA, projA+"/app:pull", 1<<30), 401, ""},
		{"a pass that names a project not its own", "GET", foreign + "/manifests/v1", r.user(projA, projB+"/app:pull", 1), 401, ""},
		{"a wildcard is a name", "GET", app + "/manifests/v1", r.user(projA, projA+"/**:pull", 1), 401, ""},

		{"mount", "POST", app + "/blobs/uploads/?mount=" + digest + "&from=" + projB + "/app", a, 202, "POST " + app + "/blobs/uploads/"},
		{"mount without from", "POST", app + "/blobs/uploads/?mount=" + digest, a, 202, "POST " + app + "/blobs/uploads/"},
		{"tags beside a digest", "PUT", app + "/manifests/" + digest + "?tag=proxcloud-1", a, 201, "PUT " + app + "/manifests/" + digest},

		{"the list of all", "GET", "/v2/_catalog", a, 401, ""},
		{"the list of all, a pass with an empty name", "GET", "/v2/_catalog", r.user(projA, ":pull", 1), 401, ""},
		{"the list of all, the portal", "GET", "/v2/_catalog?n=10", list, 200, "GET /v2/_catalog?n=10"},
		{"the portal without that name", "GET", "/v2/_catalog", r.sign(claims{"proxcloud": portal}), 401, ""},
		{"Zot's own path", "GET", "/v2/_zot/ext/mgmt", a, 404, ""},
		{"the metrics", "GET", "/metrics", a, 404, ""},
		{"a path upwards", "GET", app + "/../../" + projB + "/app/manifests/v1", a, 404, ""},
		{"a path upwards, encoded", "GET", app + "/%2e%2e/%2e%2e/" + projB + "/app/manifests/v1", a, 404, ""},
		{"a layer delete", "DELETE", app + "/blobs/" + digest, a, 404, ""},
		{"the usage", "GET", "/usage", a, 401, ""},

		{"no pass", "GET", app + "/manifests/v1", "", 401, ""},
		{"no pass, metrics", "GET", "/metrics", "", 401, ""},
		{"no pass, usage", "GET", "/usage", "", 401, ""},
		{"a good pass", "GET", app + "/manifests/v1", r.sign(good), 200, "GET " + app + "/manifests/v1"},
		{"over", "GET", app + "/manifests/v1", r.sign(with("exp", time.Now().Unix()-1)), 401, ""},
		{"without an end", "GET", app + "/manifests/v1", r.sign(with("exp", 0)), 401, ""},
		{"for another registry", "GET", app + "/manifests/v1", r.sign(with("aud", "registry.example.net")), 401, ""},
		{"of another issuer", "GET", app + "/manifests/v1", r.sign(with("iss", "x")), 401, ""},
		{"of another key", "GET", app + "/manifests/v1", signWith(other, eddsa, good), 401, ""},
		{"of another algorithm", "GET", app + "/manifests/v1", signWith(r.key, `{"alg":"none"}`, good), 401, ""},
	} {
		res, _ := r.do(c.method, c.path, c.pass, nil)
		if got := strings.Join(r.behind.asked(), "; "); res.StatusCode != c.status || got != c.behind {
			t.Errorf("%s: %d, the registry was asked %q; want %d, %q", c.name, res.StatusCode, got, c.status, c.behind)
		}
	}
	res, _ := r.do("PUT", app+"/manifests/v1", "", nil)
	want := `Bearer realm="https://` + host + `/token",service="` + host + `",scope="repository:` + projA + `/app:pull,push"`
	if got := res.Header.Get("WWW-Authenticate"); got != want {
		t.Errorf("challenge %s\nwant      %s", got, want)
	}
}

// Of a project's own registry, the portal keeps functions/ and the tags proxcloud-*. A build writes its one tag.
func TestThePortalsPlaces(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	const fn = projA + "/functions/fn-1"
	pass := func(kind, repo, tag string) string {
		return r.sign(claims{"access": grant(repo + ":pull,push"), "proxcloud": portalClaim(kind, projA, tag, 1<<30)})
	}
	for _, c := range []struct {
		name, pass, method, path string
		status                   int
	}{
		{"a customer's tag", pass("user", projA+"/app", ""), "PUT", projA + "/app/manifests/v1", 201},
		{"a tag that only looks like it", pass("user", projA+"/app", ""), "PUT", projA + "/app/manifests/proxcloud", 201},
		{"a customer moves a pin", pass("user", projA+"/app", ""), "PUT", projA + "/app/manifests/proxcloud-1", 403},
		{"a customer reads a pin", pass("user", projA+"/app", ""), "GET", projA + "/app/manifests/proxcloud-1", 200},
		{"a customer pushes a layer to functions/", pass("user", fn, ""), "POST", fn + "/blobs/uploads/", 403},
		{"a customer writes a manifest there", pass("user", fn, ""), "PUT", fn + "/manifests/v1", 403},
		{"the repository functions itself", pass("user", projA+"/functions", ""), "PUT", projA + "/functions/manifests/v1", 403},
		{"a repository that only begins the same", pass("user", projA+"/functions-x", ""), "PUT", projA + "/functions-x/manifests/v1", 201},
		{"a customer pulls there", pass("user", fn, ""), "GET", fn + "/manifests/v1", 200},
		{"a build's layer", pass("build", fn, "proxcloud-b-1"), "POST", fn + "/blobs/uploads/", 202},
		{"a build's tag", pass("build", fn, "proxcloud-b-1"), "PUT", fn + "/manifests/proxcloud-b-1", 201},
		{"another build's tag", pass("build", fn, "proxcloud-b-1"), "PUT", fn + "/manifests/proxcloud-b-2", 403},
		{"a build and an ordinary tag", pass("build", fn, "proxcloud-b-1"), "PUT", fn + "/manifests/latest", 403},
		{"a build and no tag", pass("build", fn, "proxcloud-b-1"), "PUT", fn + "/manifests/" + digest, 403},
		{"a build without a tag in its pass", pass("build", fn, ""), "PUT", fn + "/manifests/latest", 403},
		{"the portal's pin", pass("portal", projA+"/app", ""), "PUT", projA + "/app/manifests/proxcloud-1", 201},
		{"the portal in functions/", pass("portal", fn, ""), "PUT", fn + "/manifests/proxcloud-1", 201},
	} {
		if res, body := r.do(c.method, "/v2/"+c.path, c.pass, strings.NewReader("{}")); res.StatusCode != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, res.StatusCode, body, c.status)
		} else if c.status == 403 && !strings.Contains(body, `"code":"DENIED"`) {
			t.Errorf("%s: %s", c.name, body)
		}
	}
}

// The quota counts finished layers and unfinished uploads, cuts a running upload at the limit, and is one project's
// alone. What the portal writes itself passes at the limit.
func TestQuota(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	const quota = 10 * mib
	a, b := r.user(projA, projA+"/app:pull,push", quota), r.user(projB, projB+"/app:pull,push", quota)

	if status, body := r.push(projA, a, 4*mib, true); status != 201 {
		t.Fatalf("the first layer: %d %s", status, body)
	}
	if status, body := r.push(projA, a, 3*mib, false); status != 202 { // left open
		t.Fatalf("the unfinished one: %d %s", status, body)
	}
	// 7 MiB are there. The walk in between must not change what is left.
	r.walk()
	status, body := r.push(projA, a, 9*mib, true)
	if status != 403 || !strings.Contains(body, "DENIED") || !strings.Contains(body, "registry quota reached: ") || !strings.Contains(body, "Delete images") {
		t.Fatalf("over the limit: %d %s", status, body)
	}
	// What was sent before the cut may be written after it.
	eventually(t, "nothing of the cut upload is stored", func() bool { return r.onDisk(projA) > 7*mib })
	n := r.onDisk(projA)
	if n > quota {
		t.Fatalf("%d bytes on the volume, want the limit of %d at most", n, quota)
	}
	if err := os.WriteFile(filepath.Join(r.front.Storage, projA, "app", ".uploads", "rest"), make([]byte, quota-n), 0o644); err != nil {
		t.Fatal(err)
	}
	// At the limit: no new upload, no manifest; pulls and the portal's pin go on, and so does B.
	r.walk()
	m := "/v2/" + projA + "/app/manifests/"
	if res, body := r.do("PUT", m+"v1", a, bytes.NewReader(make([]byte, mib))); res.StatusCode != 403 || !strings.Contains(body, "registry quota reached") {
		t.Errorf("a manifest at the limit: %d %s", res.StatusCode, body)
	}
	if res, _ := r.do("GET", m+"v1", a, nil); res.StatusCode != 200 {
		t.Errorf("a pull at the limit: %d", res.StatusCode)
	}
	if res, body := r.do("PUT", "/v2/"+projA+"/app/blobs/uploads/rest?digest="+digest, a, nil); res.StatusCode != 403 {
		t.Errorf("the end of an upload at the limit: %d %s", res.StatusCode, body)
	}
	pin := r.sign(claims{"access": grant(projA + "/app:pull,push"), "proxcloud": portalClaim("portal", "", "", 0)})
	if res, body := r.do("PUT", m+"proxcloud-1", pin, bytes.NewReader(make([]byte, mib))); res.StatusCode != 201 {
		t.Errorf("a pin at the limit: %d %s", res.StatusCode, body)
	}
	if status, body := r.push(projB, b, 5*mib, true); status != 201 {
		t.Errorf("B, while A is at its limit: %d %s", status, body)
	}
	// The space comes back when the clean-up took the files away.
	if err := os.RemoveAll(filepath.Join(r.front.Storage, projA)); err != nil {
		t.Fatal(err)
	}
	r.walk()
	if status, body := r.push(projA, a, 5*mib, true); status != 201 {
		t.Errorf("after a delete: %d %s", status, body)
	}
	// An upload that says that it is too large is refused before it is sent.
	r.behind.asked()
	res, body := r.do("PATCH", "/v2/"+projB+"/app/blobs/uploads/u1", b, bytes.NewReader(make([]byte, 6*mib)))
	if got := r.behind.asked(); res.StatusCode != 403 || len(got) != 0 || !strings.Contains(body, "registry quota reached: an upload of 6 MiB does not fit beside 0.0 of ") {
		t.Errorf("an upload with a length over the limit: %d %s, asked %q", res.StatusCode, body, got)
	}
	if got := lengthSentence(9<<30, 21<<30/10, 10<<30); !strings.HasPrefix(got, "registry quota reached: an upload of 9.0 GiB does not fit beside 2.1 of 10 GiB, running uploads included. Delete images") {
		t.Error(got)
	}
	// A pass without a quota stores nothing.
	if status, _ := r.push(projB, r.user(projB, projB+"/app:pull,push", 0), 1, true); status != 403 {
		t.Errorf("no quota: %d", status)
	}
}

// Empty uploads and manifests that Zot refuses take no bytes, but files and directories, more of them the more parts the
// name has: they end at the quota too, also between two walks. The volume is everybody's.
func TestEmptyWritesEndAtTheQuota(t *testing.T) {
	const quota = 24 * mib
	name := func(i int) string { // 255 characters
		return projA + "/" + fmt.Sprintf("%04d", i) + strings.Repeat("/a", 113)
	}
	for what, send := range map[string]func(r *rig, name, pass string) (int, string){
		"uploads": func(r *rig, name, pass string) (int, string) {
			res, body := r.do("POST", "/v2/"+name+"/blobs/uploads/", pass, nil)
			return res.StatusCode, body
		},
		"manifests": func(r *rig, name, pass string) (int, string) {
			res, body := r.do("PUT", "/v2/"+name+"/manifests/v1", pass, strings.NewReader("{}bad"))
			return res.StatusCode, body
		},
	} {
		r := newRig(t, t.TempDir(), nil)
		r.walk()
		for i := range 100 {
			status, body := send(r, name(i), r.user(projA, name(i)+":pull,push", quota))
			if status != 403 {
				continue
			}
			if !strings.Contains(body, "registry quota reached") || i < 10 {
				t.Errorf("%s: request %d: %s", what, i, body)
			}
			break
		}
		if n := r.volume(projA); n > quota || n < quota/2 {
			t.Errorf("%s to new names take %d of a quota of %d", what, n, quota)
		}
		if n := r.counted(projA); n < r.volume(projA) {
			t.Errorf("%s: %d count, %d are there", what, n, r.volume(projA))
		}
		if status, body := r.push(projB, r.user(projB, projB+"/app:pull,push", quota), mib, true); status != 201 {
			t.Errorf("%s: B, when A is at its limit: %d %s", what, status, body)
		}
		r.walk()
		if n := r.counted(projA); n != r.volume(projA) {
			t.Errorf("%s: %d count after a walk, %d are there", what, n, r.volume(projA))
		}
		if u, _ := r.front.ledger.usage(); u.Projects[projA] != 0 {
			t.Errorf("%s: the page and the bill say %d bytes for empty files", what, u.Projects[projA])
		}
	}
}

// For an upload it does not know, Zot makes the repository and says 404 then. So the front says it, and nothing appears.
func TestUploadNobodyOpened(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	const quota = 24 * mib
	for what, q := range map[string]struct {
		method, query string
		body          func() io.Reader
	}{
		"an empty part":        {"PATCH", "", func() io.Reader { return nil }},
		"a part":               {"PATCH", "", func() io.Reader { return strings.NewReader("x") }},
		"a part, no length":    {"PATCH", "", func() io.Reader { return io.MultiReader(strings.NewReader("x")) }},
		"the end":              {"PUT", "?digest=" + digest, func() io.Reader { return nil }},
		"the end with a layer": {"PUT", "?digest=" + digest, func() io.Reader { return strings.NewReader("x") }},
	} {
		for i := range 60 {
			name := projA + "/" + fmt.Sprintf("%04d", i) + strings.Repeat("/a", 113) // 255 characters
			res, body := r.do(q.method, "/v2/"+name+"/blobs/uploads/u0"+q.query, r.user(projA, name+":pull,push", quota), q.body())
			if res.StatusCode != 404 || !strings.Contains(body, `"code":"BLOB_UPLOAD_UNKNOWN"`) {
				t.Fatalf("%s: %d %s", what, res.StatusCode, body)
			}
		}
		if got, there, n := r.behind.asked(), r.volume(projA), r.counted(projA); len(got) != 0 || there != 0 || n != 0 {
			t.Errorf("%s of an upload nobody opened: the registry was asked %d times, %d are on the volume, %d count", what, len(got), there, n)
		}
	}
}

// A write that is refused costs nothing, one that breaks costs what arrived, and writes that begin at the same moment do
// not get the same room.
func TestRefusedWritesCostNothing(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	const quota = 4 * mib
	a := r.user(projA, projA+"/app:pull,push", quota)
	m := "/v2/" + projA + "/app/manifests/v1"
	for range 100 {
		if res, body := r.do("PUT", m, a, bytes.NewReader(make([]byte, 5*mib))); res.StatusCode != 403 || !strings.Contains(body, "does not fit") {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
	}
	if n := r.counted(projA); n != 0 {
		t.Errorf("refused writes count %d bytes", n)
	}
	if res, body := r.do("PUT", m, a, bytes.NewReader(make([]byte, 3*mib))); res.StatusCode != 201 {
		t.Errorf("one that fits, after them: %d %s", res.StatusCode, body)
	}

	// The length is the client's word.
	c, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n", m, a, int64(math.MaxInt64))
	line := make([]byte, 12)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, line); err != nil || string(line) != "HTTP/1.1 403" {
		t.Errorf("the largest length there is: %q %v", line, err)
	}
	_ = c.Close()

	// 3 MiB that say so and stop after 1 hold the room of 3 while they run, and of 1 afterwards.
	b := r.user(projB, projB+"/app:pull,push", quota)
	res, _ := r.do("POST", "/v2/"+projB+"/app/blobs/uploads/", b, nil)
	at := res.Header.Get("Location")
	before := r.counted(projB)
	c, err = net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(c, "PATCH %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s", at, b, 3*mib, make([]byte, mib))
	eventually(t, "the running upload is not counted", func() bool { return r.counted(projB) == before+3*mib })
	if res, _ := r.do("PATCH", at+"-other", b, bytes.NewReader(make([]byte, 2*mib))); res.StatusCode != 403 {
		t.Errorf("2 MiB beside 3 of 4 that are on their way: %d", res.StatusCode)
	}
	r.walk()
	if n := r.counted(projB); n < before+3*mib-7*entryBytes {
		t.Errorf("a walk forgets what is still to come: %d count", n)
	}
	eventually(t, "what was sent does not arrive", func() bool { return r.onDisk(projB) == mib })
	_ = c.Close()
	eventually(t, "what was not sent still counts", func() bool { return r.counted(projB) < before+2*mib })
	if n := r.counted(projB); n < r.volume(projB) {
		t.Errorf("%d count, %d are there", n, r.volume(projB))
	}
}

// An upload is opened by an ordinary request, whatever the client sends with it: only Zot would know the name of the file.
func TestOpeningBringsNoLayer(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	a := r.user(projA, projA+"/app:pull,push", mib)
	path := "/v2/" + projA + "/app/blobs/uploads/"
	for name, body := range map[string]io.Reader{"with a length": bytes.NewReader(make([]byte, 2*mib)), "without": io.MultiReader(bytes.NewReader(make([]byte, 100)))} {
		r.behind.asked()
		res, _ := r.do("POST", path+"?digest-algorithm=sha512&digest="+digest, a, body)
		if got := strings.Join(r.behind.asked(), "; "); res.StatusCode != 202 || got != "POST "+path+"?digest-algorithm=sha512" {
			t.Errorf("%s: %d, asked %q", name, res.StatusCode, got)
		}
		if name == "with a length" && !res.Close {
			t.Error("the client is not told that the rest of its layer is not read: its next request on the connection breaks")
		}
	}
	if n := r.onDisk(projA); n != 0 {
		t.Errorf("%d bytes are stored", n)
	}
}

// After a restart no upload is taken before the volume is counted, and then the old bytes count. Pulls do not wait.
func TestRestart(t *testing.T) {
	dir := t.TempDir()
	before := newRig(t, dir, nil)
	before.walk()
	const quota = 10 * mib
	if status, _ := before.push(projA, before.user(projA, projA+"/app:pull,push", quota), 7*mib, false); status != 202 {
		t.Fatal(status)
	}

	r := newRig(t, dir, nil)
	a := r.user(projA, projA+"/app:pull,push", quota)
	type result struct {
		status int
		body   string
	}
	done := make(chan result, 1)
	go func() {
		status, body := r.push(projA, a, 5*mib, true)
		done <- result{status, body}
	}()
	if res, _ := r.do("GET", "/v2/"+projA+"/app/manifests/v1", a, nil); res.StatusCode != 200 {
		t.Errorf("a pull before the first walk: %d", res.StatusCode)
	}
	usage := r.sign(claims{"proxcloud": portalClaim("portal", "", "", 0)})
	if res, _ := r.do("GET", "/usage", usage, nil); res.StatusCode != 503 {
		t.Errorf("the usage before the first walk: %d", res.StatusCode)
	}
	select {
	case got := <-done:
		t.Fatalf("the upload did not wait for the first walk: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
	r.walk()
	if got := <-done; got.status != 403 {
		t.Errorf("5 MiB beside 7 of 10 from before the restart: %d %s", got.status, got.body)
	}
	res, body := r.do("GET", "/usage", usage, nil)
	var u Usage
	if err := json.Unmarshal([]byte(body), &u); err != nil || res.StatusCode != 200 || u.Projects[projA] != 7*mib || u.MeasuredAt.IsZero() ||
		u.Volume.SizeBytes != 100 || u.Volume.FreeBytes != 50 || u.Volume.FreeShare != 0.5 {
		t.Errorf("usage %d %s", res.StatusCode, body)
	}
}

// A file that is there twice while a walk passes (Zot renames a finished upload from .uploads to blobs) is counted once,
// and the bytes that come in during a walk are in the quota's number whether the walk saw them or not.
func TestUploadThatEndsDuringAWalk(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	repo := filepath.Join(r.front.Storage, projA, "app")
	for _, d := range []string{".uploads", "blobs"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".uploads", "u"), make([]byte, mib), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(repo, ".uploads", "u"), filepath.Join(repo, "blobs", "u")); err != nil {
		t.Fatal(err)
	}
	r.walk()
	if u, _ := r.front.ledger.usage(); u.Projects[projA] != mib {
		t.Errorf("billed %d bytes, want %d", u.Projects[projA], mib)
	}
	// Bytes that come in after a walk looked: they count, and are not billed.
	l := r.front.ledger
	began := l.start()
	found, err := measure(l.root)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := r.push(projA, r.user(projA, projA+"/app:pull,push", 1<<30), 5*mib, true); status != 201 {
		t.Fatal(status, body)
	}
	l.finish(began, found)
	if n := r.counted(projA); n < r.volume(projA) {
		t.Errorf("%d bytes count after the walk, %d are there", n, r.volume(projA))
	}
	if u, _ := l.usage(); u.Projects[projA] != mib {
		t.Errorf("billed %d bytes, want %d", u.Projects[projA], mib)
	}
	r.walk()
	if n := r.counted(projA); n != r.volume(projA) {
		t.Errorf("%d bytes count after the next walk, %d are there: what a walk has seen counts twice for ever", n, r.volume(projA))
	}
}

// What the front has sent and the registry has not yet written counts through every walk, and what a walk finds of a
// running upload counts once. Neither is billed before it is there.
func TestWalkDuringAWrite(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	const quota = 10 * mib
	a := r.user(projA, projA+"/app:pull,push", quota)
	_, _ = r.push(projA, a, 0, false) // makes the repository
	r.walk()
	empty := r.counted(projA)

	// A manifest is written when its last byte is there.
	body, more := io.Pipe()
	status := make(chan int, 1)
	go func() {
		res, _ := r.do("PUT", "/v2/"+projA+"/app/manifests/v1", a, body)
		status <- res.StatusCode
	}()
	_, _ = more.Write(make([]byte, mib-1))
	eventually(t, "the manifest does not arrive", func() bool { return r.counted(projA) >= empty+mib-1 })
	for range 3 {
		r.walk()
		if n := r.counted(projA); n < empty+mib-1 {
			t.Fatalf("%d bytes count after a walk, want at least %d", n, empty+mib-1)
		}
		if u, _ := r.front.ledger.usage(); u.Projects[projA] != 0 {
			t.Errorf("billed %d bytes of a manifest that is not there", u.Projects[projA])
		}
	}
	_, _ = more.Write([]byte("x"))
	_ = more.Close()
	if got := <-status; got != 201 {
		t.Fatal(got)
	}
	if n := r.counted(projA); n < r.volume(projA) {
		t.Errorf("%d count, %d are there", n, r.volume(projA))
	}
	r.walk()
	if n := r.counted(projA); n != r.volume(projA) {
		t.Errorf("%d count after the next walk, %d are there", n, r.volume(projA))
	}

	// An upload of 6 of the 10 MiB runs through walks: it is not cut, though each finds what is there of it.
	at := "/v2/" + projA + "/app/blobs/uploads/u1"
	body, more = io.Pipe()
	go func() {
		res, _ := r.do("PATCH", at, a, body)
		status <- res.StatusCode
	}()
	for i := range int64(6) {
		_, _ = more.Write(make([]byte, mib))
		eventually(t, "the upload does not arrive", func() bool { return r.onDisk(projA) == (i+2)*mib })
		r.walk()
		if n, there := r.counted(projA), r.volume(projA); n != there {
			t.Errorf("after %d MiB %d count, %d are there", i+1, n, there)
		}
	}
	if res, body := r.do("PATCH", at, a, strings.NewReader("x")); res.StatusCode != 503 || !strings.Contains(body, "still writes") {
		t.Errorf("a second request to the same upload: %d %s", res.StatusCode, body)
	}
	_ = more.Close()
	if got := <-status; got != 202 {
		t.Errorf("an upload that walks pass by: %d", got)
	}
	if n, there := r.counted(projA), r.volume(projA); n != there {
		t.Errorf("at its end %d count, %d are there", n, there)
	}
	// Its end makes the directory that the first layer of a repository goes to.
	r.walk()
	if err := os.RemoveAll(filepath.Join(r.front.Storage, projA, "app", "blobs", "sha256")); err != nil {
		t.Fatal(err)
	}
	r.walk()
	if res, body := r.do("PUT", at+"?digest="+digest, a, nil); res.StatusCode != 201 {
		t.Fatal(res.StatusCode, body)
	}
	if n, there := r.counted(projA), r.volume(projA); n < there {
		t.Errorf("after its end %d count, %d are there", n, there)
	}
}

// When a client leaves, Zot may still be writing what it was sent. That counts until a walk that began afterwards has
// ended, and one more, and then no longer.
func TestWriteWithoutAnAnswer(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	l := r.front.ledger
	w := &write{charged: mib}
	if _, err := l.begin(projA, w, 1<<30); err != nil {
		t.Fatal(err)
	}
	began := l.start()
	l.end(projA, w, false)
	l.finish(began, nil)
	for i, want := range []int64{mib, mib, 0} {
		if n := r.counted(projA); n != want {
			t.Errorf("walk %d: %d count, want %d", i, n, want)
		}
		l.start() // one that fails changes nothing
		r.walk()
	}

	// An answer that breaks off ends the write as well.
	zot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, _ := http.NewResponseController(w).Hijack()
		_, _ = io.WriteString(c, "HTTP/1.1 202 Accepted\r\nContent-Length: 5\r\n\r\nx")
		_ = c.Close()
	}))
	t.Cleanup(zot.Close)
	r.front.zot.Host = strings.TrimPrefix(zot.URL, "http://")
	q, _ := http.NewRequest("POST", r.url+"/v2/"+projA+"/app/blobs/uploads/", nil)
	q.Header.Set("Authorization", "Bearer "+r.user(projA, projA+"/app:pull,push", 1<<30))
	if res, err := http.DefaultTransport.RoundTrip(q); err == nil {
		_ = res.Body.Close()
	}
	eventually(t, "a write runs for ever", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.of(projA).running) == 0 && l.of(projA).ended > 0
	})
}

// What a walk finds of a running upload is what its file has more than at the beginning, or all of it when the file has
// become a layer.
func TestWhatAWalkFindsOfAnUpload(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	dir := filepath.Join(r.front.Storage, projA)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file, l := filepath.Join(dir, "u"), r.front.ledger
	if err := os.WriteFile(file, make([]byte, 2*mib), 0o644); err != nil {
		t.Fatal(err)
	}
	r.walk()
	w := &write{file: file, charged: 3 * mib}
	if _, err := l.begin(projA, w, 1<<30); err != nil {
		t.Fatal(err)
	}
	for size, late := range map[int64]int64{2 * mib: 3 * mib, 3 * mib: 2 * mib, 5 * mib: 0} {
		if err := os.Truncate(file, size); err != nil {
			t.Fatal(err)
		}
		r.walk()
		if n, want := r.counted(projA), r.volume(projA)+late; n != want {
			t.Errorf("%d bytes in the file: %d count, want %d", size, n, want)
		}
	}
	if err := os.Rename(file, filepath.Join(dir, "layer")); err != nil {
		t.Fatal(err)
	}
	r.walk()
	if n, there := r.counted(projA), r.volume(projA); n != there {
		t.Errorf("as a layer: %d count, %d are there", n, there)
	}
}

// A walk that fails changes no number. What is no project's directory is not looked at: nobody but root may read
// lost+found.
func TestWalkThatFails(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	if os.Getuid() == 0 {
		t.Skip("root may read everything")
	}
	if err := os.Mkdir(filepath.Join(r.front.Storage, "lost+found"), 0); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.front.Storage, projA)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, mib), 0o644); err != nil {
		t.Fatal(err)
	}
	r.walk()
	w := &write{charged: mib}
	_, _ = r.front.ledger.begin(projA, w, 1<<30)
	r.front.ledger.end(projA, w, true)
	before := r.counted(projA)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := r.front.ledger.walk(); err == nil {
		t.Fatal("a directory that cannot be read is no error")
	}
	u, ok := r.front.ledger.usage()
	if after := r.counted(projA); after != before || !ok || u.Projects[projA] != mib {
		t.Errorf("after a failed walk %d count and %d are billed, want %d and %d", after, u.Projects[projA], before, mib)
	}
}

// Little free space stops new uploads of everybody first, and running ones later. Pulls go on.
func TestVolumeWall(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	a := r.user(projA, projA+"/app:pull,push", 1<<30)
	var share atomic.Value
	share.Store(0.11)
	r.front.ledger.space = func() (int64, int64, float64) { return 100, 1, share.Load().(float64) }
	open := func() (int, string) {
		res, body := r.do("POST", "/v2/"+projA+"/app/blobs/uploads/", a, nil)
		return res.StatusCode, res.Header.Get("Location") + body
	}
	status, at := open()
	if status != 202 {
		t.Fatal(status)
	}
	share.Store(0.09)
	other := r.user(projA, projA+"/other:pull,push", 1<<30)
	begin := func() (int, string) {
		res, body := r.do("POST", "/v2/"+projA+"/other/blobs/uploads/", other, nil)
		return res.StatusCode, body
	}
	if status, body := begin(); status != 403 || !strings.Contains(body, "almost full") {
		t.Errorf("a new push with 9%% free: %d %s", status, body)
	}
	// Docker opens an upload for the image's config when all layers are there.
	if status, body := open(); status != 202 {
		t.Errorf("the next upload of a running push with 9%% free: %d %s", status, body)
	}
	if res, body := r.do("PATCH", at, a, bytes.NewReader(make([]byte, mib))); res.StatusCode != 202 {
		t.Errorf("a running upload with 9%% free: %d %s", res.StatusCode, body)
	}
	manifest := func(name, pass string) (int, string) {
		res, body := r.do("PUT", "/v2/"+projA+"/"+name+"/manifests/v1", pass, strings.NewReader("{}"))
		return res.StatusCode, body
	}
	if status, body := manifest("other", other); status != 403 || !strings.Contains(body, "almost full") {
		t.Errorf("a manifest of no push that runs with 9%% free: %d %s", status, body)
	}
	if status, body := manifest("app", a); status != 201 {
		t.Errorf("the manifest of the running push with 9%% free: %d %s", status, body)
	}
	r.front.ledger.of(projA).pushes[projA+"/app"] = time.Now().Add(-pushFor + time.Second)
	if status, body := open(); status != 202 {
		t.Errorf("an upload at the end of the push's hour with 9%% free: %d %s", status, body)
	}
	if at := r.front.ledger.of(projA).pushes[projA+"/app"]; time.Since(at) < pushFor/2 {
		t.Error("uploads with 9% free renew the hour of a push: it never ends")
	}
	r.front.ledger.of(projA).pushes[projA+"/app"] = time.Now().Add(-pushFor - time.Minute)
	if status, _ := manifest("app", a); status != 403 {
		t.Errorf("a manifest long after the push with 9%% free: %d", status)
	}
	if status, _ := open(); status != 403 {
		t.Errorf("an upload long after the push with 9%% free: %d", status)
	}
	r.walk()
	if n := len(r.front.ledger.of(projA).pushes); n != 0 {
		t.Errorf("%d pushes are remembered for ever", n)
	}
	r.front.ledger.of(projA).pushes[projA+"/app"] = time.Now()
	share.Store(0.04)
	r.behind.asked()
	if res, body := r.do("PUT", at+"?digest="+digest, a, nil); res.StatusCode != 403 || !strings.Contains(body, "almost full") {
		t.Errorf("the end of an upload with 4%% free: %d %s", res.StatusCode, body)
	}
	if status, _ := manifest("app", a); status != 403 {
		t.Errorf("the manifest of the running push with 4%% free: %d", status)
	}
	if status, _ := open(); status != 403 {
		t.Errorf("the next upload of the running push with 4%% free: %d", status)
	}
	if got := r.behind.asked(); len(got) != 0 {
		t.Errorf("with 4%% free the registry was asked %q", got)
	}
	pin := r.sign(claims{"access": grant(projA + "/app:pull,push"), "proxcloud": portalClaim("portal", "", "", 0)})
	if status, body := manifest("app", pin); status != 201 {
		t.Errorf("the portal's pin with 4%% free: %d %s", status, body)
	}
	if res, body := r.do("PATCH", at, a, bytes.NewReader(make([]byte, mib))); res.StatusCode != 403 || !strings.Contains(body, "almost full") {
		t.Errorf("a running upload with 4%% free: %d %s", res.StatusCode, body)
	}
	if res, _ := r.do("GET", "/v2/"+projA+"/app/manifests/v1", a, nil); res.StatusCode != 200 {
		t.Errorf("a pull with 4%% free: %d", res.StatusCode)
	}
	if _, _, free := volumeSpace(t.TempDir()); free <= 0 || free > 1 {
		t.Errorf("free share of a real volume: %v", free)
	}
	if _, _, free := volumeSpace("/does/not/exist"); free != 0 {
		t.Errorf("a volume that cannot be asked has %v free", free)
	}
}

// slow is a body that gives its first byte at once and the rest when it is let go.
type slow struct {
	first bool
	wait  chan struct{}
}

func (s *slow) Read(b []byte) (int, error) {
	if !s.first {
		s.first = true
		b[0] = 1
		return 1, nil
	}
	<-s.wait
	return 0, io.EOF
}

// A project has a number of uploads at a time. One more waits, and another project does not notice.
func TestUploadsAtATime(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	a, b := r.user(projA, projA+"/app:pull,push", 1<<30), r.user(projB, projB+"/app:pull,push", 1<<30)
	var at []string
	for range 10 {
		at = append(at, r.open(projA, a))
	}
	wait := make(chan struct{})
	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			r.do("PATCH", at[i], a, &slow{wait: wait})
		})
	}
	places := r.front.ledger.of(projA).places
	eventually(t, "8 uploads do not run", func() bool { return len(places) == 8 })
	ninth := make(chan string, 3)
	for what, q := range map[string]struct {
		method, path string
		body         io.Reader
	}{
		"202 a layer":   {"PATCH", at[8], strings.NewReader("x")},
		"202 opening":   {"POST", "/v2/" + projA + "/app/blobs/uploads/", nil},
		"201 finishing": {"PUT", at[9] + "?digest=" + digest, nil},
	} {
		go func() {
			res, _ := r.do(q.method, q.path, a, q.body)
			ninth <- fmt.Sprint(res.StatusCode == map[byte]int{'1': 201, '2': 202}[what[2]], " ", what, ": ", res.StatusCode)
		}()
	}
	if status, body := r.push(projB, b, mib, true); status != 201 {
		t.Errorf("another project: %d %s", status, body)
	}
	pin := r.sign(claims{"access": grant(projA + "/app:pull,push"), "proxcloud": portalClaim("portal", "", "", 0)})
	if res, _ := r.do("PUT", "/v2/"+projA+"/app/manifests/proxcloud-1", pin, strings.NewReader("{}")); res.StatusCode != 201 {
		t.Errorf("a pin beside the uploads: %d", res.StatusCode)
	}
	select {
	case status := <-ninth:
		t.Errorf("the ninth write did not wait: %s", status)
	case <-time.After(200 * time.Millisecond):
	}
	close(wait)
	all.Wait()
	for range 3 {
		if got := <-ninth; !strings.HasPrefix(got, "true ") {
			t.Errorf("the ninth write after the others: %s", got)
		}
	}
}

// A client that hangs loses its connection and its project's place; one that is only slow does not.
func TestClientThatHangs(t *testing.T) {
	was := stall
	stall = 300 * time.Millisecond
	t.Cleanup(func() { stall = was })
	r := newRig(t, t.TempDir(), nil)
	r.walk()
	a := r.user(projA, projA+"/app:pull,push", 1<<30)
	send := func(chunks int, pause time.Duration, end string) string {
		at := r.open(projA, a)
		c, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_, _ = fmt.Fprintf(c, "PATCH %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nTransfer-Encoding: chunked\r\n\r\n", at, a)
		for range chunks {
			_, _ = io.WriteString(c, "1\r\nx\r\n")
			time.Sleep(pause)
		}
		_, _ = io.WriteString(c, end)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 12)
		_, _ = io.ReadFull(c, b)
		return string(b)
	}
	if got := send(5, 150*time.Millisecond, "0\r\n\r\n"); got != "HTTP/1.1 202" {
		t.Errorf("a slow client: %q", got)
	}
	if got := send(1, 0, ""); got != "HTTP/1.1 502" {
		t.Errorf("a client that hangs: %q", got)
	}
	if n := len(r.front.ledger.of(projA).places); n != 0 {
		t.Errorf("%d places are still taken", n)
	}
}

// A client that takes nothing of an answer loses its connection too, and Zot its reader.
func TestClientThatDoesNotRead(t *testing.T) {
	was := stall
	stall = 300 * time.Millisecond
	t.Cleanup(func() { stall = was })
	r := newRig(t, t.TempDir(), nil)
	ended := make(chan struct{})
	zot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		defer close(ended)
		for q.Context().Err() == nil {
			if _, err := w.Write(make([]byte, mib)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(zot.Close)
	r.front.zot.Host = strings.TrimPrefix(zot.URL, "http://")
	c, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = fmt.Fprintf(c, "GET /v2/%s/app/blobs/%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", projA, digest, r.user(projA, projA+"/app:pull", 1))
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the answer to a client that does not read never ends")
	}
}

// Ready follows Zot.
func TestReady(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	status := http.StatusOK
	zot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/readyz" {
			t.Errorf("asked %s", q.URL.Path)
		}
		w.WriteHeader(status)
	}))
	r.front.zot.Host = strings.TrimPrefix(zot.URL, "http://")
	if err := r.front.Ready(context.Background()); err != nil {
		t.Error(err)
	}
	status = http.StatusServiceUnavailable
	if r.front.Ready(context.Background()) == nil {
		t.Error("ready while Zot is not")
	}
	zot.Close()
	if r.front.Ready(context.Background()) == nil {
		t.Error("ready without Zot")
	}
}

const (
	goodToken = "pcr_0123456789012345678901234567890123456789"
	badToken  = "pcr_ffffffffffffffffffffffffffffffffffffffff"
)

// The login goes to the portal and its answer comes back. A login that can be none is refused here.
func TestToken(t *testing.T) {
	var asked []string
	r := newRig(t, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, secret, _ := r.BasicAuth()
		asked = append(asked, r.URL.RequestURI()+" "+user+" "+secret)
		switch secret {
		case goodToken:
			_, _ = w.Write([]byte(`{"token":"x"}`))
		case badToken:
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED"}]}`))
		default:
			if user == "fn.fn-0123456789abcdef" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"errors":[{"code":"DENIED"}]}`))
				return
			}
			if user == "fn.fn-0123456789abcdee" {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"message":"inner words"}`))
				return
			}
			_, _ = w.Write([]byte("<html>"))
		}
	}))
	derived := strings.Repeat("x", 43)
	for _, c := range []struct {
		name, method, query, user, secret string
		status                            int
		body, asked                       string
	}{
		{"a good one", "GET", "?service=elsewhere&scope=repository:p/a:pull&scope=repository:p/b:pull&account=me", "me", goodToken, 200, `{"token":"x"}`,
			TokenRoute + "?scope=repository%3Ap%2Fa%3Apull&scope=repository%3Ap%2Fb%3Apull&service=" + host + " me " + goodToken},
		{"a wrong one", "GET", "", "me", badToken, 401, `{"errors":[{"code":"UNAUTHORIZED"}]}`, TokenRoute + "?service=" + host + " me " + badToken},
		{"a function's", "GET", "", "fn.fn-0123456789abcdef", derived, 403, `{"errors":[{"code":"DENIED"}]}`, TokenRoute + "?service=" + host + " fn.fn-0123456789abcdef " + derived},
		{"something else answers", "GET", "", "fn.fn-0123456789abcded", derived, 503, "not available", TokenRoute + "?service=" + host + " fn.fn-0123456789abcded " + derived},
		{"the portal fails", "GET", "", "fn.fn-0123456789abcdee", derived, 503, "not available", TokenRoute + "?service=" + host + " fn.fn-0123456789abcdee " + derived},
		{"no login", "GET", "", "", "", 401, badLogin, ""},
		{"a password", "GET", "", "me", "hunter2", 401, badLogin, ""},
		{"a derived one of nobody", "GET", "", "me", derived, 401, badLogin, ""},
		{"containerd's POST", "POST", "", "me", goodToken, 405, "", ""},
	} {
		asked = nil
		q, _ := http.NewRequest(c.method, r.url+"/token"+c.query, nil)
		if c.user != "" {
			q.SetBasicAuth(c.user, c.secret)
		}
		res, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if got := strings.Join(asked, "; "); res.StatusCode != c.status || !strings.Contains(string(b), c.body) || got != c.asked {
			t.Errorf("%s: %d %s, asked %q", c.name, res.StatusCode, b, got)
		}
		if (res.StatusCode == 401) != (res.Header.Get("WWW-Authenticate") == `Basic realm="registry"`) || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers %v", c.name, res.Header)
		}
	}
}

// 1,000 wrong logins from one address do not lock out a right one from the same address, and the portal never has more
// than its number of them at once.
func TestWrongLoginsLockNobodyOut(t *testing.T) {
	var now, most atomic.Int32
	r := newRig(t, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		if _, secret, _ := r.BasicAuth(); secret != goodToken {
			w.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	login := func(secret string) int {
		q := httptest.NewRequest("GET", "/token", nil)
		q.SetBasicAuth("me", secret)
		w := httptest.NewRecorder()
		r.front.ServeHTTP(w, q)
		return w.Code
	}
	var all sync.WaitGroup
	for i := range 1000 {
		all.Go(func() {
			sum := sha256.Sum256(fmt.Append(nil, i))
			if got := login("pcr_" + hex.EncodeToString(sum[:20])); got != 401 {
				t.Errorf("wrong login: %d", got)
			}
		})
	}
	for range 20 {
		if got := login(goodToken); got != 200 {
			t.Errorf("a right login beside them: %d", got)
		}
	}
	all.Wait()
	if n := most.Load(); n > tokenRequests {
		t.Errorf("%d token requests at once, want at most %d", n, tokenRequests)
	}
}

func TestNewAndParseKey(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	got, err := ParseKey(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	if err != nil || !got.Equal(pub) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ParseKey([]byte("x")); err == nil {
		t.Error("a key that is no PEM is taken")
	}
	good := Config{Host: host, PortalURL: "https://portal.example.org", PassKey: pub, Zot: "http://127.0.0.1:5000", Storage: "/x", UploadsPerProject: 1, Log: slog.New(slog.DiscardHandler)}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"plain http to the portal": func(c *Config) { c.PortalURL = "http://portal.example.org" },
		"a path of the portal":     func(c *Config) { c.PortalURL += "/api" },
		"no host":                  func(c *Config) { c.Host = "" },
		"a host with a scheme":     func(c *Config) { c.Host = "https://" + host },
		"no key":                   func(c *Config) { c.PassKey = nil },
		"no uploads":               func(c *Config) { c.UploadsPerProject = 0 },
		"Zot without a scheme":     func(c *Config) { c.Zot = "127.0.0.1:5000" },
	} {
		c := good
		change(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
}
