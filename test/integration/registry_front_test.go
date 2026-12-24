//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/registryfront"
)

// The Zot the front is written for. The chart proxcloud-registry pins the same.
const registryZot = "ghcr.io/project-zot/zot-minimal-linux-amd64:v2.1.24@sha256:d471b023e81a1654d0c8bc85034d6424a50186af06aeb4f3ea75b69cb75d6568"

const (
	regA     = "aaaaaaaaaaaaaaaaaaaaaaaa"
	regB     = "bbbbbbbbbbbbbbbbbbbbbbbb"
	regC     = "cccccccccccccccccccccccc"
	regD     = "dddddddddddddddddddddddd"
	regQuota = 24 << 20
)

// registryLogins are the logins the stand-in portal knows.
var registryLogins = map[string]struct {
	project, kind, tag string
	push               bool
}{
	"pcr_" + strings.Repeat("a", 40): {project: regA, kind: "user", push: true},
	"pcr_" + strings.Repeat("b", 40): {project: regB, kind: "user", push: true},
	"pcr_" + strings.Repeat("c", 40): {project: regA, kind: "user"},
	"pcr_" + strings.Repeat("d", 40): {project: regA, kind: "build", tag: "proxcloud-b-1", push: true},
}

type registryRig struct {
	t     *testing.T
	key   ed25519.PrivateKey
	host  string // 127.0.0.1:<port>, the registry as Docker knows it: plain HTTP, handed on to the front (dockerSide)
	front string // 127.0.0.1:<port> of the front itself, HTTPS with the test's own certificate
	data  string // Zot's storage: a directory, or a volume of Docker's
	asked atomic.Int32
}

func (r *registryRig) sign(project, kind, tag string, access []any) string {
	body, _ := json.Marshal(map[string]any{"iss": "proxcloud", "sub": kind, "aud": r.host, "iat": time.Now().Add(-time.Minute).Unix(),
		"exp": time.Now().Add(5 * time.Minute).Unix(), "access": access,
		"proxcloud": map[string]any{"project": project, "kind": kind, "quotaBytes": regQuota, "tag": tag}})
	b64 := base64.RawURLEncoding.EncodeToString
	s := b64([]byte(`{"alg":"EdDSA","typ":"JWT"}`)) + "." + b64(body)
	return s + "." + b64(ed25519.Sign(r.key, []byte(s)))
}

func registryAccess(name string, actions ...string) any {
	return map[string]any{"type": "repository", "name": name, "actions": actions}
}

// token answers as the portal does: a pass for what the login has of the scopes, 403 with a sentence for a push it has
// not, 401 for a login nobody knows.
func (r *registryRig) token(w http.ResponseWriter, q *http.Request) {
	r.asked.Add(1)
	_, secret, _ := q.BasicAuth()
	l, ok := registryLogins[secret]
	fail := func(status int, code, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q}]}`, code, msg)
	}
	if q.URL.Path != registryfront.TokenRoute || q.URL.Query().Get("service") != r.host {
		fail(http.StatusBadRequest, "UNKNOWN", "not the token service: "+q.URL.String())
		return
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		fail(http.StatusUnauthorized, "UNAUTHORIZED", "unknown, revoked or expired registry token")
		return
	}
	access := []any{}
	for _, s := range q.URL.Query()["scope"] {
		part := strings.Split(s, ":")
		push := strings.Contains(part[2], "push")
		if !strings.HasPrefix(part[1], l.project+"/") || push && !l.push {
			if push {
				fail(http.StatusForbidden, "DENIED", "this token has no access to the repository")
				return
			}
			continue
		}
		access = append(access, registryAccess(part[1], strings.Split(part[2], ",")...))
	}
	if len(access) == 0 && q.URL.Query().Has("scope") {
		fail(http.StatusForbidden, "DENIED", "this token has no access to the repository")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	pass := r.sign(l.project, l.kind, l.tag, access)
	_ = json.NewEncoder(w).Encode(map[string]any{"token": pass, "access_token": pass, "expires_in": 300})
}

func (r *registryRig) docker(args ...string) (string, error) {
	return r.dockerWithin(time.Minute, args...)
}

func (r *registryRig) dockerWithin(limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return string(out), err
}

func (r *registryRig) must(args ...string) string {
	r.t.Helper()
	out, err := r.docker(args...)
	if err != nil {
		r.t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

// raw is one request to the front with a pass of the test's own.
func (r *registryRig) raw(method, path, pass string, body []byte, header ...string) (*http.Response, string) {
	r.t.Helper()
	q, _ := http.NewRequest(method, "https://"+r.front+path, bytes.NewReader(body))
	q.Host = r.host
	if pass != "" {
		q.Header.Set("Authorization", "Bearer "+pass)
	}
	for i := 0; i < len(header); i += 2 {
		q.Header.Set(header[i], header[i+1])
	}
	c := http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, ForceAttemptHTTP2: true, DisableKeepAlives: true}} // the test's own certificate
	res, err := c.Do(q)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.ProtoMajor != 1 { // the limit on connections would be none on requests
		r.t.Errorf("%s %s over %s", method, path, res.Proto)
	}
	return res, string(b)
}

// dockerSide is the registry for Docker, in plain HTTP. Docker takes any certificate from a registry on a loopback address,
// but with containerd's image store it may not take it from that registry's token service (29.4.3 does not, 29.10.2 does).
// So the front keeps its TLS, and this passes everything on as it is: only an https:// that names this registry (the realm
// of a 401, a Location) becomes http://.
func (r *registryRig) dockerSide() http.Handler {
	return &httputil.ReverseProxy{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableCompression: true}, // the test's own certificate
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(&url.URL{Scheme: "https", Host: r.front})
			p.Out.Host = p.In.Host
		},
		ModifyResponse: func(res *http.Response) error {
			for _, h := range []string{"WWW-Authenticate", "Location"} {
				if v := res.Header.Get(h); v != "" {
					res.Header.Set(h, strings.Replace(v, "https://"+r.host+"/", "http://"+r.host+"/", 1))
				}
			}
			return nil
		},
	}
}

// newRegistryRig runs the front as the chart does: the sandbox-proxy binary and Zot in one network, Zot on its loopback
// address, both over data, and a portal that the front trusts by SSL_CERT_FILE.
func newRegistryRig(t *testing.T, data string) *registryRig {
	t.Helper()
	r := &registryRig{t: t, data: data}
	var pub ed25519.PublicKey
	pub, r.key, _ = ed25519.GenerateKey(nil)
	conf := t.TempDir()
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(conf, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	write("pass.pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	certKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, 32))
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"portal.test"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, certKey.Public(), certKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(certKey)
	write("tls.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}))
	write("tls.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))

	ln, err := net.Listen("tcp", "0.0.0.0:0") // the containers reach it over Docker's bridge
	if err != nil {
		t.Fatal(err)
	}
	portal := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(r.token)},
		TLS: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: certKey}}}}
	portal.StartTLS()
	t.Cleanup(portal.Close)

	build := exec.Command("go", "build", "-o", filepath.Join(conf, "sandbox-proxy"), "github.com/mutex-solutions/proxcloud/cmd/sandbox-proxy")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	docker := httptest.NewServer(r.dockerSide())
	t.Cleanup(docker.Close)
	r.host = docker.Listener.Addr().String()
	write("zot.json", fmt.Appendf(nil, `{"distSpecVersion":"1.1.1",
		"storage":{"rootDirectory":"/var/lib/registry","dedupe":false,"commit":true,"gc":true,"gcDelay":"1h","gcInterval":"15m"},
		"http":{"address":"127.0.0.1","port":"5000","compat":["docker2s2"],"auth":{"bearer":{"realm":"https://%s/token","service":"%s","issuer":"proxcloud","cert":"/conf/pass.pub"}}},
		"log":{"level":"warn"}}`, r.host, r.host))
	// A network of its own: its gateway is this machine, where the portal listens.
	name := fmt.Sprintf("proxcloud-registry-front-%d", ln.Addr().(*net.TCPAddr).Port)
	r.must("network", "create", name)
	t.Cleanup(func() { _, _ = r.docker("network", "rm", name) })
	gateway := r.must("network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", name)
	run := func(name string, args ...string) {
		t.Cleanup(func() {
			if t.Failed() {
				out, _ := r.docker("logs", name)
				t.Logf("%s\n%s", name, out)
			}
			_, _ = r.docker("rm", "-f", "-v", name)
		})
		r.must(append([]string{"run", "-d", "--name", name, "--read-only", "--cap-drop", "ALL", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
			"-v", conf + ":/conf:ro"}, args...)...)
	}
	for try := 1; ; try++ { // ghcr.io is slow on some days
		out, err := r.dockerWithin(3*time.Minute, "pull", "-q", registryZot)
		if err == nil {
			break
		}
		if try == 3 {
			t.Fatalf("docker pull %s, three times: %v\n%s", registryZot, err, out)
		}
		t.Logf("docker pull %s, try %d: %v\n%s", registryZot, try, err, out)
		time.Sleep(5 * time.Second)
	}
	run(name+"-zot", "--network", name, "--add-host", "portal.test:"+gateway, "-p", "127.0.0.1::8443", "-p", "127.0.0.1::8081", "-v", r.data+":/var/lib/registry", registryZot, "serve", "/conf/zot.json")
	run(name+"-front", "--network", "container:"+name+"-zot", "-v", r.data+":/var/lib/registry:ro", "--entrypoint", "/conf/sandbox-proxy",
		"-e", "REGISTRY_HOST="+r.host, "-e", fmt.Sprintf("REGISTRY_PORTAL_URL=https://portal.test:%d", ln.Addr().(*net.TCPAddr).Port),
		"-e", "REGISTRY_UPSTREAM=http://127.0.0.1:5000", "-e", "REGISTRY_DATA_DIR=/var/lib/registry", "-e", "REGISTRY_PUBLIC_KEY_FILE=/conf/pass.pub",
		"-e", "REGISTRY_TLS_DIR=/conf", "-e", "SSL_CERT_FILE=/conf/tls.crt", registryZot, "registry-front")
	r.front = r.must("port", name+"-zot", "8443/tcp")
	// The chart's probes ask there.
	defer func() {
		for _, path := range []string{"/healthz", "/readyz"} {
			res, err := http.Get("http://" + r.must("port", name+"-zot", "8081/tcp") + path)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Errorf("%s: %d", path, res.StatusCode)
			}
		}
	}()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		c, err := tls.Dial("tcp", r.front, &tls.Config{InsecureSkipVerify: true})
		if err == nil {
			_ = c.Close()
			if res, _ := r.raw("GET", "/usage", r.sign("", "portal", "", nil), nil); res.StatusCode == http.StatusOK {
				return r // Zot is up well before the first measurement
			}
		}
		if time.Now().After(end) {
			t.Fatalf("the front does not serve: %v", err)
		}
	}
}

// image makes a local image of one layer of n random bytes, named name, and removes it at the end.
func (r *registryRig) image(name string, n int) {
	r.t.Helper()
	dir := r.t.TempDir()
	b := make([]byte, n)
	_, _ = rand.Read(b)
	if err := os.WriteFile(filepath.Join(dir, "data"), b, 0o644); err != nil {
		r.t.Fatal(err)
	}
	tar := exec.Command("tar", "-cf", filepath.Join(dir, "x.tar"), "-C", dir, "data")
	if out, err := tar.CombinedOutput(); err != nil {
		r.t.Fatalf("%v %s", err, out)
	}
	r.must("import", filepath.Join(dir, "x.tar"), name)
	r.t.Cleanup(func() { _, _ = r.docker("rmi", "-f", name) })
}

// login logs Docker in with the token of that letter and answers the directory of its settings. Nobody knows "f".
func (r *registryRig) login(letter string) string {
	r.t.Helper()
	dir := r.t.TempDir()
	out, err := r.docker("--config", dir, "login", "-u", "me", "-p", "pcr_"+strings.Repeat(letter, 40), r.host)
	if ok := letter != "f"; (err == nil) != ok {
		r.t.Fatalf("docker login with %s: %v\n%s", letter, err, out)
	}
	return dir
}

// Docker itself and the real Zot behind the front: login, push, pull, the refusals as Docker prints them.
func TestRegistryFrontWithDockerAndZot(t *testing.T) {
	r := newRegistryRig(t, t.TempDir())
	a, b, pull := r.login("a"), r.login("b"), r.login("c")
	r.login("f") // a login nobody knows

	app := r.host + "/" + regA + "/app:v1"
	r.image(app, 4<<20)
	before := r.asked.Load()
	r.must("--config", a, "push", app)
	if n := r.asked.Load() - before; n != 1 {
		t.Errorf("a push asked for %d passes, want 1", n)
	}
	for name, dir := range map[string]string{"the pushing login": a, "a pull login": pull} {
		r.must("rmi", "-f", app)
		if out, err := r.docker("--config", dir, "pull", app); err != nil {
			t.Errorf("pull with %s: %v\n%s", name, err, out)
		}
	}
	denied := func(what, sentence string, args ...string) {
		t.Helper()
		out, err := r.docker(args...)
		if err == nil || !strings.Contains(out, sentence) {
			t.Errorf("%s: %v\n%s", what, err, out)
		}
		t.Logf("%s: docker prints %q", what, out[strings.LastIndexByte(strings.TrimSpace(out), '\n')+1:])
	}
	// Docker up to 28 prints "denied: " before the sentence, Docker 29 "error from registry: ".
	const noAccess = "this token has no access to the repository"
	denied("B pulls from A", noAccess, "--config", b, "pull", app)
	denied("B pushes to A", noAccess, "--config", b, "push", app)
	denied("a pull login pushes", noAccess, "--config", pull, "push", app)

	// The layer is in A's other repository: Docker asks for a mount, gets an ordinary upload and goes on.
	second := r.host + "/" + regA + "/second:v1"
	r.must("tag", app, second)
	t.Cleanup(func() { _, _ = r.docker("rmi", "-f", second) })
	r.must("--config", a, "push", second)

	// 8 of 24 MiB are taken. 20 more do not fit: Docker says why, and B does not notice.
	large := r.host + "/" + regA + "/large:v1"
	r.image(large, 20<<20)
	denied("over the quota", "registry quota reached: ", "--config", a, "push", large)
	var stored int64
	_ = filepath.Walk(filepath.Join(r.data, regA), func(_ string, i os.FileInfo, err error) error {
		if err == nil && i.Mode().IsRegular() {
			stored += i.Size()
		}
		return nil
	})
	if stored > regQuota || stored < 8<<20 { // Zot removes a cut upload itself, sooner or later
		t.Errorf("A has %d bytes on the volume, want at most %d", stored, regQuota)
	}
	theirs := r.host + "/" + regB + "/app:v1"
	r.image(theirs, 20<<20)
	r.must("--config", b, "push", theirs)

	// What the portal does with passes of its own, at A's limit.
	portal := r.sign("", "portal", "", []any{registryAccess(regA+"/app", "pull", "push", "delete")})
	manifests := "/v2/" + regA + "/app/manifests/"
	accept := []string{"Accept", "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"}
	res, manifest := r.raw("GET", manifests+"v1", portal, nil, accept...)
	typ := res.Header.Get("Content-Type")
	if res.StatusCode != 200 || typ == "" {
		t.Fatalf("manifest: %d %s", res.StatusCode, manifest)
	}
	if res, body := r.raw("PUT", manifests+"proxcloud-1", portal, []byte(manifest), "Content-Type", typ); res.StatusCode != 201 {
		t.Errorf("a pin at the limit: %d %s", res.StatusCode, body)
	}
	customer := r.sign(regA, "user", "", []any{registryAccess(regA+"/app", "pull", "push")})
	for _, c := range []struct {
		name, method, path string
		status             int
	}{
		{"moves a pin", "PUT", manifests + "proxcloud-1", 403},
		{"lists all", "GET", "/v2/_catalog", 401},
		{"reads the usage", "GET", "/usage", 401},
		{"deletes", "DELETE", manifests + "v1", 401},
	} {
		if res, body := r.raw(c.method, c.path, customer, []byte(manifest), "Content-Type", typ); res.StatusCode != c.status {
			t.Errorf("a customer %s: %d %s, want %d", c.name, res.StatusCode, body, c.status)
		}
	}
	// Zot lists what a pass names, and everything for a pass that names the empty repository alone.
	if res, body := r.raw("GET", "/v2/_catalog", r.sign("", "portal", "", []any{registryAccess("", "pull")}), nil); res.StatusCode != 200 || !strings.Contains(body, regA+"/app") || !strings.Contains(body, regB+"/app") {
		t.Errorf("the portal's list: %d %s", res.StatusCode, body)
	}
	if res, body := r.raw("DELETE", manifests+"v1", portal, nil); res.StatusCode != 202 {
		t.Errorf("the portal deletes a tag: %d %s", res.StatusCode, body)
	}
	if res, body := r.raw("GET", "/v2/"+regA+"/app/tags/list", portal, nil); !strings.Contains(body, `["proxcloud-1"]`) {
		t.Errorf("tags after it: %d %s", res.StatusCode, body)
	}

	// A build's login writes its one tag. B still has room, so nothing here is the quota's doing.
	build := func(project string) string {
		return r.sign(project, "build", "proxcloud-b-1", []any{registryAccess(project+"/app", "pull", "push")})
	}
	theirM := "/v2/" + regB + "/app/manifests/"
	res, manifest = r.raw("GET", theirM+"v1", build(regB), nil, accept...)
	for tag, status := range map[string]int{"proxcloud-b-1": 201, "proxcloud-b-2": 403, "latest": 403} {
		if got, body := r.raw("PUT", theirM+tag, build(regB), []byte(manifest), "Content-Type", res.Header.Get("Content-Type")); got.StatusCode != status {
			t.Errorf("a build writes %s: %d %s, want %d", tag, got.StatusCode, body, status)
		}
	}
	// Zot takes tags beside a digest. The front does not hand them on.
	user := r.sign(regB, "user", "", []any{registryAccess(regB+"/app", "pull", "push")})
	if got, body := r.raw("PUT", theirM+res.Header.Get("Docker-Content-Digest")+"?tag=proxcloud-b-9", user, []byte(manifest), "Content-Type", res.Header.Get("Content-Type")); got.StatusCode != 201 {
		t.Errorf("a manifest by digest: %d %s", got.StatusCode, body)
	}
	// The front knows a running upload by its file: Zot has it under the name in the upload's address. One request that
	// opens an upload and brings the layer is an ordinary opening. The front does not read that layer: above 256 KiB Go's
	// server would close the connection while it is still being sent.
	open, _ := r.raw("POST", "/v2/"+regB+"/app/blobs/uploads/?digest=sha256:"+strings.Repeat("0", 64), user, make([]byte, 128<<10))
	at, err := open.Location()
	if err != nil || open.StatusCode != 202 {
		t.Fatalf("an opened upload: %d %v", open.StatusCode, err)
	}
	if res, body := r.raw("PATCH", at.Path, user, make([]byte, 1000)); res.StatusCode != 202 {
		t.Errorf("a part of it: %d %s", res.StatusCode, body)
	}
	if info, err := os.Stat(filepath.Join(r.data, regB, "app", ".uploads", filepath.Base(at.Path))); err != nil || info.Size() != 1000 {
		t.Errorf("its file: %v %v", info, err)
	}
	if _, body := r.raw("GET", "/v2/"+regB+"/app/tags/list", user, nil); strings.Contains(body, "proxcloud-b-9") || !strings.Contains(body, "proxcloud-b-1") {
		t.Errorf("tags of B: %s", body)
	}

	// Zot makes a repository for a manifest that it refuses, a directory for each part of the name. C's quota ends that,
	// and nobody else notices.
	for i := 0; ; i++ {
		name := fmt.Sprintf("%s/%04d%s", regC, i, strings.Repeat("/a", 113))
		res, body := r.raw("PUT", "/v2/"+name+"/manifests/v1", r.sign(regC, "user", "", []any{registryAccess(name, "pull", "push")}), []byte("{}"),
			"Content-Type", "application/vnd.oci.image.manifest.v1+json")
		if res.StatusCode == 403 && strings.Contains(body, "registry quota reached") {
			break
		}
		if res.StatusCode != 400 || i == 100 {
			t.Fatalf("a manifest that is none, number %d: %d %s", i, res.StatusCode, body)
		}
	}
	entries := 0
	_ = filepath.Walk(filepath.Join(r.data, regC), func(string, os.FileInfo, error) error { entries++; return nil })
	if entries<<14 > regQuota || entries < 500 {
		t.Errorf("C has %d files and directories, want at most one for each 16 KiB of its quota (%d)", entries, regQuota>>14)
	}
	// For an upload it does not know Zot would make one too. The front does not ask it, so nothing appears, whatever is sent.
	for i := range 60 {
		name := fmt.Sprintf("%s/%04d%s", regD, i, strings.Repeat("/a", 113))
		pass := r.sign(regD, "user", "", []any{registryAccess(name, "pull", "push")})
		at := "/v2/" + name + "/blobs/uploads/00000000-0000-4000-8000-000000000000"
		for _, q := range []struct {
			method, path string
			body         []byte
		}{{"PATCH", at, nil}, {"PATCH", at, []byte("x")}, {"PUT", at + "?digest=sha256:" + strings.Repeat("0", 64), []byte("x")}} {
			if res, body := r.raw(q.method, q.path, pass, q.body); res.StatusCode != 404 || !strings.Contains(body, "BLOB_UPLOAD_UNKNOWN") {
				t.Fatalf("%s with %d bytes to an upload nobody opened: %d %s", q.method, len(q.body), res.StatusCode, body)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(r.data, regD)); !os.IsNotExist(err) {
		t.Errorf("writes to uploads nobody opened are on the volume: %v", err)
	}
	if res, body := r.raw("POST", "/v2/"+regB+"/app/blobs/uploads/", user, nil); res.StatusCode != 202 {
		t.Errorf("B, when C is at its limit: %d %s", res.StatusCode, body)
	}
}

// A push that began above 10 % of free space ends below it: Docker opens one more upload, for the image's config, when all
// layers are there. A push that begins below 10 % is refused, and pulls go on.
func TestRegistryFrontOnAVolumeThatFills(t *testing.T) {
	volume := fmt.Sprintf("proxcloud-registry-front-%d", time.Now().UnixNano())
	if out, err := exec.Command("docker", "volume", "create", "--opt", "type=tmpfs", "--opt", "device=tmpfs",
		"--opt", fmt.Sprintf("o=size=100m,uid=%d", os.Getuid()), volume).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", volume).Run() })
	r := newRegistryRig(t, volume)
	free := func() float64 {
		var u registryfront.Usage
		if _, body := r.raw("GET", "/usage", r.sign("", "portal", "", nil), nil); json.Unmarshal([]byte(body), &u) != nil {
			t.Fatal(body)
		}
		return u.Volume.FreeShare
	}
	// The portal has no quota, so its pass fills the volume.
	fill := r.sign("", "portal", "", []any{registryAccess(regC+"/fill", "pull", "push")})
	res, body := r.raw("POST", "/v2/"+regC+"/fill/blobs/uploads/", fill, nil)
	at, err := res.Location()
	if err != nil {
		t.Fatal(res.StatusCode, body)
	}
	if res, body := r.raw("PATCH", at.Path, fill, make([]byte, 87<<20)); res.StatusCode != 202 {
		t.Fatal(res.StatusCode, body)
	}
	a, b := r.login("a"), r.login("b")
	app, theirs := r.host+"/"+regA+"/app:v1", r.host+"/"+regB+"/app:v1"
	r.image(app, 5<<20)
	r.image(theirs, 1<<20)
	if share := free(); share < 0.10 {
		t.Fatalf("%.3f of the volume is free before the push", share)
	}
	r.must("--config", a, "push", app)
	if share := free(); share >= 0.10 || share < 0.05 {
		t.Fatalf("%.3f of the volume is free after the push, want between 0.05 and 0.10", share)
	}
	if out, err := r.docker("--config", b, "push", theirs); err == nil || !strings.Contains(out, "the registry's storage is almost full") {
		t.Errorf("a push that begins below 10 %%: %v\n%s", err, out)
	}
	r.must("rmi", "-f", app)
	r.must("--config", a, "pull", app)
}
