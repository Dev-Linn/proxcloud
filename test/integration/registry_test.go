//go:build integration

package integration

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/registry"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/billingjob"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	ociImageType = "application/vnd.oci.image.manifest.v1+json"
	ociIndexType = "application/vnd.oci.image.index.v1+json"

	dockerImageType = "application/vnd.docker.distribution.manifest.v2+json"
	dockerListType  = "application/vnd.docker.distribution.manifest.list.v2+json"
)

// siteRegistry is https://<regHost> as the portal reaches it: the real registry, behind a front that answers /usage and,
// like the platform's own, lets a request pass only when the pass names its repository and action. In place of a socket it
// is the portal's HTTP transport.
type siteRegistry struct {
	*regFixture
	zot string

	mu     sync.Mutex
	down   bool
	usage  string                    // the answer of /usage; "" = 503, nothing measured yet
	before func(method, path string) // runs ahead of a request of the portal
}

func newSiteRegistry(t *testing.T) *siteRegistry {
	t.Helper()
	f := newRegFixture(t)
	s := &siteRegistry{regFixture: f, zot: f.startZot(t.Context())}
	f.h.SetRegistryHTTPForTest(&http.Client{Transport: s})
	return s
}

func (s *siteRegistry) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	down, usage, before := s.down, s.usage, s.before
	s.mu.Unlock()
	if down {
		return nil, errors.New("connection refused")
	}
	if r.URL.Scheme != "https" || r.URL.Host != regHost {
		return nil, fmt.Errorf("the portal asks %s", r.URL)
	}
	answer := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	var pass registry.Claims
	if parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "."); len(parts) == 3 {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(raw, &pass)
	}
	if pass.Portal.Kind != registry.KindPortal || pass.Audience != regHost {
		return answer(http.StatusUnauthorized, "")
	}
	if r.URL.Path == "/usage" {
		if usage == "" {
			return answer(http.StatusServiceUnavailable, "")
		}
		return answer(http.StatusOK, usage)
	}
	action, repo := "pull", ""
	if r.Method == http.MethodDelete {
		action = "delete"
	}
	if rest := strings.TrimPrefix(r.URL.Path, "/v2/"); rest != "" && rest != "_catalog" {
		repo = rest[:max(strings.LastIndex(rest, "/tags/"), strings.LastIndex(rest, "/manifests/"), strings.LastIndex(rest, "/blobs/"))]
	}
	if r.URL.Path != "/v2/" && !slices.ContainsFunc(pass.Access, func(a registry.Access) bool { return a.Name == repo && slices.Contains(a.Actions, action) }) {
		return answer(http.StatusUnauthorized, "")
	}
	if before != nil {
		before(r.Method, r.URL.Path)
	}
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, _ = strings.Cut(s.zot, "://")
	return http.DefaultTransport.RoundTrip(r)
}

func (s *siteRegistry) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// raw asks the real registry itself, with a pass for everything in repo.
func (s *siteRegistry) raw(method, repo, path, contentType string, body []byte) (int, http.Header, string) {
	s.t.Helper()
	pass, _, err := registry.Sign(s.key, registry.Claims{Audience: regHost, Access: []registry.Access{{Type: "repository", Name: repo, Actions: []string{"pull", "push", "delete"}}}}, time.Now(), nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if !strings.HasPrefix(path, "http") {
		path = s.zot + path
	}
	req, _ := http.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+pass)
	req.Header.Set("Accept", strings.Join([]string{ociImageType, ociIndexType, dockerImageType, dockerListType}, ", "))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(out)
}

func (s *siteRegistry) blob(repo string, content []byte) string {
	s.t.Helper()
	digest := "sha256:" + hashOf(string(content))
	code, header, body := s.raw(http.MethodPost, repo, "/v2/"+repo+"/blobs/uploads/", "", nil)
	if code == http.StatusAccepted {
		code, _, body = s.raw(http.MethodPut, repo, header.Get("Location")+"?digest="+url.QueryEscape(digest), "application/octet-stream", content)
	}
	if code != http.StatusCreated {
		s.t.Fatalf("upload to %s: %d %s", repo, code, body)
	}
	return digest
}

// manifest stores a manifest under a tag ("" = by its digest alone) and answers its digest and length.
func (s *siteRegistry) manifest(repo, tag, mediaType string, content []byte) (string, int) {
	s.t.Helper()
	digest := "sha256:" + hashOf(string(content))
	ref := tag
	if ref == "" {
		ref = digest
	}
	if code, _, body := s.raw(http.MethodPut, repo, "/v2/"+repo+"/manifests/"+ref, mediaType, content); code != http.StatusCreated {
		s.t.Fatalf("manifest %s:%s: %d %s", repo, tag, code, body)
	}
	return digest, len(content)
}

// ociLayer is 1000 bytes that every image of a repository shares.
var ociLayer = bytes.Repeat([]byte("x"), 1000)

// image pushes an image whose configuration holds what, and answers its digest, its manifest's length and its size.
func (s *siteRegistry) image(repo, tag, what string) (digest string, length int, size int64) {
	s.t.Helper()
	config := []byte(fmt.Sprintf(`{"architecture":"amd64","os":"linux","created":"2026-05-02T09:00:00Z","what":%q}`, what))
	manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},`+
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":%d}]}`, ociImageType, s.blob(repo, config), len(config), s.blob(repo, ociLayer), len(ociLayer))
	digest, length = s.manifest(repo, tag, ociImageType, []byte(manifest))
	return digest, length, int64(len(config) + len(ociLayer))
}

// dockerList pushes a multi-platform image in Docker's own format, as older tools do, of one image for each of whats.
func (s *siteRegistry) dockerList(repo, tag string, whats ...string) (list string, images []string) {
	s.t.Helper()
	var parts []string
	for _, what := range whats {
		config := []byte(fmt.Sprintf(`{"architecture":"amd64","os":"linux","what":%q}`, what))
		digest, length := s.manifest(repo, "", dockerImageType, []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.docker.container.image.v1+json","digest":%q,"size":%d},`+
			`"layers":[{"mediaType":"application/vnd.docker.image.rootfs.diff.tar.gzip","digest":%q,"size":%d}]}`, dockerImageType, s.blob(repo, config), len(config), s.blob(repo, ociLayer), len(ociLayer))))
		images = append(images, digest)
		parts = append(parts, fmt.Sprintf(`{"mediaType":%q,"digest":%q,"size":%d,"platform":{"architecture":"amd64","os":"linux"}}`, dockerImageType, digest, length))
	}
	list, _ = s.manifest(repo, tag, dockerListType, []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[%s]}`, dockerListType, strings.Join(parts, ","))))
	return list, images
}

// index pushes a multi-platform image of the given ones.
func (s *siteRegistry) index(repo, tag string, images map[string]int) string {
	s.t.Helper()
	digest, _ := s.indexOf(repo, tag, ociImageType, images)
	return digest
}

// indexOf is index for parts of another type: an index can hold others.
func (s *siteRegistry) indexOf(repo, tag, partType string, images map[string]int) (string, int) {
	s.t.Helper()
	var parts []string
	for _, digest := range slices.Sorted(maps.Keys(images)) {
		parts = append(parts, fmt.Sprintf(`{"mediaType":%q,"digest":%q,"size":%d}`, partType, digest, images[digest]))
	}
	return s.manifest(repo, tag, ociIndexType, []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[%s]}`, ociIndexType, strings.Join(parts, ","))))
}

func (s *siteRegistry) retag(repo, digest, tag string) {
	s.t.Helper()
	code, header, body := s.raw(http.MethodGet, repo, "/v2/"+repo+"/manifests/"+digest, "", nil)
	if code != http.StatusOK {
		s.t.Fatalf("read %s@%s: %d", repo, digest, code)
	}
	s.manifest(repo, tag, header.Get("Content-Type"), []byte(body))
}

// there reports that the registry has the image or the tag.
func (s *siteRegistry) there(repo, ref string) bool {
	s.t.Helper()
	code, _, _ := s.raw(http.MethodHead, repo, "/v2/"+repo+"/manifests/"+ref, "", nil)
	if code != http.StatusOK && code != http.StatusNotFound {
		s.t.Fatalf("%s %s: %d", repo, ref, code)
	}
	return code == http.StatusOK
}

// deployment records a function of project pa and a deployment of it.
func (s *siteRegistry) deployment(fn, image, digest, state string) {
	s.t.Helper()
	id := "fn-" + hashOf(fn)[:16]
	if found, err := s.db.C("functions").Exists(s.t.Context(), pgdoc.M{"_id": id}); err != nil {
		s.t.Fatal(err)
	} else if !found {
		mustInsert(s.t, s.db, "functions", pgdoc.M{"_id": id, "projectId": "pa", "serviceId": "sbx", "name": fn})
	}
	mustInsert(s.t, s.db, "function_deployments", pgdoc.M{"functionId": id, "projectId": "pa", "image": image, "imageDigest": digest, "state": state})
}

func (s *siteRegistry) get(sub, path string, out any) int {
	s.t.Helper()
	code, body := s.do(sub, http.MethodGet, path, "")
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			s.t.Fatalf("%s: %v %s", path, err, body)
		}
	}
	return code
}

func (s *siteRegistry) row(proj string) *cloud.CloudResource {
	s.t.Helper()
	row, err := s.rows.FindByServiceIDAndExternalID(s.t.Context(), "reg", proj)
	if err != nil {
		s.t.Fatal(err)
	}
	return row
}

// What the page reads: a project's own repositories without its id, in pages; tags with the digest, size and date of
// the image, of one platform or several, and the functions that need them. Nothing of another project's.
func TestRegistryRepositoriesAndTags(t *testing.T) {
	s := newSiteRegistry(t)
	v1, v1len, size := s.image("pa/apps/api", "v1", "1")
	s.retag("pa/apps/api", v1, "stable")
	v2, v2len, _ := s.image("pa/apps/api", "v2", "2") // its configuration is as long, and the layer is the same
	multi := s.index("pa/apps/api", "multi", map[string]int{v1: v1len, v2: v2len})
	s.index("pa/apps/api", "sparse", map[string]int{v1: v1len, "sha256:" + strings.Repeat("0", 64): 5})
	deep, deepLen, _ := s.image("pa/apps/api", "", "3")
	inner, innerLen := s.indexOf("pa/apps/api", "", ociImageType, map[string]int{deep: deepLen})
	nested, _ := s.indexOf("pa/apps/api", "nested", ociIndexType, map[string]int{inner: innerLen})
	s.image("pa/jobs", "a", "1")
	s.image("pb/secret", "b", "1")

	host := regHost + "/pa/apps/api"
	s.deployment("by-tag", regHost+":443/pa/apps/api:v2", v2, "ACTIVE") // the same registry
	s.deployment("other-port", regHost+":8443/pa/apps/api:v2", v2, "ACTIVE")
	s.deployment("deep", host+":gone", deep, "SUPERSEDED")
	s.deployment("by-tag", host+":v2", "", "FAILED")
	s.deployment("went-back", host+":gone", v1, "SUPERSEDED")           // a rollback asks for the digest that ran
	s.deployment("by-digest", host+":other@"+multi, v1, "SUPERSEDED")   // and for the one it was deployed by, if it was
	s.deployment("failed", host+":stable", "", "FAILED")                // nothing goes back to it
	s.deployment("elsewhere", "docker.io/pa/apps/api:v1", "", "ACTIVE") // another registry

	type repos struct {
		Data   []string
		Paging struct {
			Limit, Total int
			NextMarker   string
		}
	}
	var page, rest repos
	if code := s.get(sbxA, "/project/pa/registry/repositories?limit=1", &page); code != http.StatusOK || !slices.Equal(page.Data, []string{"apps/api"}) ||
		page.Paging.Total != 2 || page.Paging.NextMarker != "apps/api" {
		t.Fatalf("first page: %d %+v", code, page)
	}
	if code := s.get(sbxA, "/project/pa/registry/repositories?limit=1&after=apps%2Fapi", &rest); code != http.StatusOK || !slices.Equal(rest.Data, []string{"jobs"}) || rest.Paging.NextMarker != "" {
		t.Fatalf("last page: %d %+v", code, rest)
	}

	type tag struct {
		Name, Digest string
		SizeBytes    *int64
		CreatedAt    *time.Time
		UsedBy       []string
	}
	var tags struct{ Data []tag }
	if code := s.get(sbxA, "/project/pa/registry/tags?repository=apps/api", &tags); code != http.StatusOK || len(tags.Data) != 6 {
		t.Fatalf("tags: %d %+v", code, tags)
	}
	for _, g := range tags.Data {
		w := map[string]tag{
			"v1":     {Digest: v1, SizeBytes: &size, UsedBy: []string{"went-back"}},
			"stable": {Digest: v1, SizeBytes: &size, UsedBy: []string{"went-back"}},
			"v2":     {Digest: v2, SizeBytes: &size, UsedBy: []string{"by-tag"}},
			"multi":  {Digest: multi, SizeBytes: ptrTo(2*size - int64(len(ociLayer))), UsedBy: []string{"by-digest", "by-tag", "went-back"}},
			"nested": {Digest: nested, SizeBytes: &size, UsedBy: []string{"deep"}},
			"sparse": {Digest: g.Digest, UsedBy: []string{"went-back"}},
		}[g.Name]
		if g.Digest != w.Digest || (g.SizeBytes == nil) != (w.SizeBytes == nil) || g.SizeBytes != nil && *g.SizeBytes != *w.SizeBytes || !slices.Equal(g.UsedBy, w.UsedBy) {
			t.Errorf("tag %s: %+v (size %v), want %+v", g.Name, g, g.SizeBytes, w)
		}
		if g.CreatedAt == nil || !g.CreatedAt.Equal(time.Date(2026, 5, 2, 9, 0, 0, 0, time.UTC)) {
			t.Errorf("tag %s: created %v", g.Name, g.CreatedAt)
		}
	}

	for _, c := range []struct {
		what, sub, path string
		want            int
		msg             string
	}{
		{"another tenant", sbxB, "/project/pa/registry", http.StatusNotFound, ""},
		{"another tenant's repositories", sbxB, "/project/pa/registry/repositories", http.StatusNotFound, ""},
		{"another tenant's tags", sbxB, "/project/pa/registry/tags?repository=jobs", http.StatusNotFound, ""},
		{"a repository that is not there", sbxA, "/project/pa/registry/tags?repository=none", http.StatusNotFound, "Repository not found"},
		{"a path out of the project", sbxA, "/project/pa/registry/tags?repository=../pb/secret", http.StatusNotFound, "Repository not found"},
		{"no repository", sbxA, "/project/pa/registry/tags", http.StatusNotFound, "Repository not found"},
	} {
		if code, body := s.do(c.sub, http.MethodGet, c.path, ""); code != c.want || !strings.Contains(body, c.msg) {
			t.Errorf("%s: %d %s, want %d %s", c.what, code, body, c.want, c.msg)
		}
	}
	s.set(func() { s.down = true })
	for _, path := range []string{"/project/pa/registry/repositories", "/project/pa/registry/tags?repository=jobs"} {
		if code, body := s.do(sbxA, http.MethodGet, path, ""); code != http.StatusServiceUnavailable || strings.Contains(body, "refused") {
			t.Errorf("%s while the registry is away: %d %s", path, code, body)
		}
	}
}

func ptrTo[T any](v T) *T { return &v }

// A tag goes alone while another tag names its image, also one that comes after the first look; the last tag takes the
// image along. What a kept deployment of a function needs, and what the platform owns, stays.
func TestRegistryTagDelete(t *testing.T) {
	s := newSiteRegistry(t)
	const repo = "pa/app"
	del := func(sub, repository, tag string) (int, string) {
		return s.do(sub, http.MethodDelete, "/project/pa/registry/tags?"+url.Values{"repository": {repository}, "tag": {tag}}.Encode(), "")
	}
	deleted := func(what, tag string, wantImage bool) {
		t.Helper()
		if code, body := del(sbxA, "app", tag); code != http.StatusOK || !strings.Contains(body, fmt.Sprintf(`"imageDeleted":%v`, wantImage)) {
			t.Errorf("%s: %d %s, want the image deleted: %v", what, code, body, wantImage)
		}
		if s.there(repo, tag) {
			t.Errorf("%s: the tag %s is still there", what, tag)
		}
	}

	one, _, _ := s.image(repo, "one", "1")
	s.retag(repo, one, "same")
	deleted("another tag names the image", "one", false)
	if !s.there(repo, one) || !s.there(repo, "same") {
		t.Fatal("the image went with a tag that was not its last")
	}
	deleted("the last tag", "same", true)
	if s.there(repo, one) {
		t.Error("the image without a tag is still there")
	}

	late, _, _ := s.image(repo, "late", "late")
	s.set(func() {
		s.before = func(method, path string) {
			if method == http.MethodDelete && strings.HasSuffix(path, "/late") {
				s.retag(repo, late, "proxcloud-dep-1")
			}
		}
	})
	deleted("a tag that comes after the first look", "late", false)
	s.set(func() { s.before = nil })
	if !s.there(repo, late) || !s.there(repo, "proxcloud-dep-1") {
		t.Error("the image that got another tag meanwhile is gone")
	}

	// Whoever pins an image holds the project's lock: the delete waits, and then finds the pin.
	pinned, _, _ := s.image(repo, "pinned", "pinned")
	done := make(chan string, 1)
	if _, err := s.db.WithAdvisoryLock(t.Context(), "registry:pa", false, func() error {
		go func() {
			code, body := del(sbxA, "app", "pinned")
			done <- fmt.Sprint(code, body)
		}()
		time.Sleep(700 * time.Millisecond)
		if !s.there(repo, "pinned") {
			t.Error("the delete did not wait for the lock")
		}
		s.retag(repo, pinned, "proxcloud-dep-2")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := <-done; !strings.HasPrefix(got, "200") || !strings.Contains(got, `"imageDeleted":false`) || !s.there(repo, pinned) {
		t.Errorf("a pin made at the same time: %s", got)
	}

	// Functions. No tag of an image that one needs goes: the other tag that names it can be moved by the next push.
	amd, amdLen, _ := s.image(repo, "amd", "amd")
	arm, armLen, _ := s.image(repo, "", "arm")
	multi := s.index(repo, "multi", map[string]int{amd: amdLen, arm: armLen})
	s.image(repo, "live", "live")
	s.image(repo, "port", "port")
	s.retag(repo, amd, "amd-too")
	moved := false
	s.set(func() {
		s.before = func(method, path string) {
			if method == http.MethodDelete && strings.HasSuffix(path, "/amd") {
				moved = true
				s.retag(repo, late, "amd-too")
			}
		}
	})
	host := regHost + "/" + repo
	s.deployment("runs", host+":live", "", "ACTIVE")
	s.deployment("back", host+":x", arm, "SUPERSEDED")
	s.deployment("rolls", host+"@"+amd, amd, "DEPLOYING")
	s.deployment("https", regHost+":443/"+repo+":port", "", "ACTIVE")
	for tag, fn := range map[string]string{"live": "runs", "multi": "back", "port": "https", "amd": "rolls", "amd-too": "rolls"} {
		if code, body := del(sbxA, "app", tag); code != http.StatusConflict || !strings.Contains(body, "Function "+fn+" needs this image") || !s.there(repo, tag) {
			t.Errorf("%s, which a function needs: %d %s", tag, code, body)
		}
	}
	if moved || !s.there(repo, amd) {
		t.Error("a delete was sent for an image that a function needs")
	}
	s.set(func() { s.before = nil })
	if _, err := s.db.C("function_deployments").DeleteMany(t.Context(), pgdoc.M{"projectId": "pa"}); err != nil {
		t.Fatal(err)
	}
	deleted("one tag of two", "amd-too", false)
	deleted("a part of an image that stays", "amd", false) // the registry refuses the digest
	if !s.there(repo, amd) || !s.there(repo, multi) {
		t.Error("the multi-platform image lost a part")
	}

	// A multi-platform image takes its parts along, but none that has a tag of its own or belongs to another image too.
	lone, loneLen, _ := s.image(repo, "", "lone")
	inner, innerLen := s.indexOf(repo, "", ociImageType, map[string]int{lone: loneLen, amd: amdLen})
	s.indexOf(repo, "nested", ociIndexType, map[string]int{inner: innerLen})
	s.deployment("deep", host+":gone", lone, "SUPERSEDED")
	if code, body := del(sbxA, "app", "nested"); code != http.StatusConflict || !strings.Contains(body, "Function deep") {
		t.Errorf("an index in an index, with an image that a function needs: %d %s", code, body)
	}
	if _, err := s.db.C("function_deployments").DeleteMany(t.Context(), pgdoc.M{"projectId": "pa"}); err != nil {
		t.Fatal(err)
	}
	deleted("an index in an index", "nested", true)
	if s.there(repo, inner) || s.there(repo, lone) || !s.there(repo, amd) {
		t.Errorf("parts of the deleted image: index %v, image %v; the part of another image: %v", s.there(repo, inner), s.there(repo, lone), s.there(repo, amd))
	}
	s.retag(repo, multi, "multi-too")
	digests := 0
	s.set(func() {
		s.before = func(method, path string) {
			if method == http.MethodDelete && strings.Contains(path, "/sha256:") {
				digests++
			}
		}
	})
	deleted("a multi-platform image with another tag", "multi-too", false)
	if digests != 0 {
		t.Errorf("%d deletes by digest were sent for an image that has another tag", digests)
	}
	s.set(func() { s.before = nil })
	s.retag(repo, arm, "arm")
	deleted("the multi-platform image", "multi", true)
	if s.there(repo, amd) || !s.there(repo, arm) {
		t.Errorf("a part without a tag: %v, one with a tag: %v", s.there(repo, amd), s.there(repo, arm))
	}

	// The same in Docker's own format.
	list, own := s.dockerList(repo, "docker", "d1", "d2")
	other, _ := s.dockerList(repo, "docker-other", "d2", "d3")
	deleted("a Docker manifest list", "docker", true)
	if s.there(repo, list) || s.there(repo, own[0]) || !s.there(repo, own[1]) || !s.there(repo, other) {
		t.Errorf("after the list's delete: list %v, its image %v; the image it shared %v, the other list %v",
			s.there(repo, list), s.there(repo, own[0]), s.there(repo, own[1]), s.there(repo, other))
	}

	// What cannot be looked through is not deleted while a function needs some image of the repository.
	parts := map[string]int{}
	for i := range 101 {
		parts["sha256:"+hashOf(fmt.Sprint(i))] = 5
	}
	s.index(repo, "large", parts)
	s.deployment("somewhere", host+":gone", "sha256:"+hashOf("elsewhere"), "SUPERSEDED")
	if code, body := del(sbxA, "app", "large"); code != http.StatusConflict || !strings.Contains(body, "function somewhere") || !s.there(repo, "large") {
		t.Errorf("an image with 101 parts: %d %s", code, body)
	}
	if _, err := s.db.C("function_deployments").DeleteMany(t.Context(), pgdoc.M{"projectId": "pa"}); err != nil {
		t.Fatal(err)
	}
	deleted("the same when no function needs a digest there", "large", true)

	s.image("pa/functions/fn-1", "build", "f")
	s.image(repo, "stays", "stays")
	s.image("pb/app", "b", "b")
	mustInsert(t, s.db, "users", pgdoc.M{"sub": "sub-v", "email": "v@example.org"})
	mustInsert(t, s.db, "organization_members", pgdoc.M{"organizationId": "oa", "sub": "sub-v", "roles": []string{"VIEWER"}})
	mustInsert(t, s.db, "roleDefinition", pgdoc.M{"organizationId": "oa", "name": "VIEWER", "permissions": []string{"project:cloud_resource:read"}})
	if _, err := s.db.C("project").PushToArray(t.Context(), pgdoc.M{"_id": "pa"}, "memberships", pgdoc.M{"sub": "sub-v", "role": "MEMBER"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, sub, repository, tag string
		want                       int
		msg                        string
	}{
		{"a pin", sbxA, "app", "proxcloud-dep-1", http.StatusForbidden, "platform's"},
		{"a build's image", sbxA, "functions/fn-1", "build", http.StatusForbidden, "platform's"},
		{"a tag that is not there", sbxA, "app", "one", http.StatusNotFound, "Tag not found"},
		{"a digest for a tag", sbxA, "app", late, http.StatusNotFound, "Tag not found"},
		{"a repository that is not there", sbxA, "none", "x", http.StatusNotFound, "Repository not found"},
		{"another project's repository", sbxA, "../pb/app", "b", http.StatusNotFound, "Repository not found"},
		{"another tenant", sbxB, "app", "stays", http.StatusNotFound, ""},
		{"a member who may only read", "sub-v", "app", "stays", http.StatusForbidden, ""},
	} {
		if code, body := del(c.sub, c.repository, c.tag); code != c.want || !strings.Contains(body, c.msg) {
			t.Errorf("%s: %d %s, want %d %s", c.what, code, body, c.want, c.msg)
		}
	}
	if !s.there("pb/app", "b") || !s.there("pa/functions/fn-1", "build") || !s.there(repo, "stays") {
		t.Error("a refused delete deleted")
	}
	if code := s.get("sub-v", "/project/pa/registry/repositories", &struct{}{}); code != http.StatusOK {
		t.Errorf("the control: that member reads: %d", code)
	}
	var last pgdoc.M
	if found, err := s.db.C("auditEvent").FindOne(t.Context(), pgdoc.M{"projectId": "pa", "resourceMetadata.field": "registryTag", "resourceMetadata.tag": "multi"}, &last); err != nil || !found ||
		!strings.Contains(fmt.Sprint(last), multi) || !strings.Contains(fmt.Sprint(last), "imageDeleted:true") {
		t.Errorf("audit event: %v %v %v", found, err, last)
	}
}

// A registry that fails once the tag is gone: the answer says that the image is still to go, and the usage job deletes it,
// unless it has a tag again or a function needs it by then.
func TestRegistryTagDeleteGoesOn(t *testing.T) {
	s := newSiteRegistry(t)
	const repo = "pa/app"
	s.set(func() { s.usage = `{"measuredAt":"2026-12-24T10:00:00Z","projects":{}}` })
	failing := func(tag string) {
		t.Helper()
		s.set(func() {
			s.before = func(method, _ string) {
				if method == http.MethodDelete {
					s.set(func() { s.down = true })
				}
			}
		})
		if code, body := s.do(sbxA, http.MethodDelete, "/project/pa/registry/tags?repository=app&tag="+tag, ""); code != http.StatusOK || !strings.Contains(body, `"imageDeleted":false,"cleanupPending":true`) {
			t.Errorf("%s: %d %s", tag, code, body)
		}
		s.h.SyncRegistryUsage(t.Context()) // it is still away
		s.set(func() { s.down, s.before = false, nil })
		if s.there(repo, tag) {
			t.Fatalf("the tag %s is still there: the failure came too early for this test", tag)
		}
	}
	left := func() int64 {
		n, err := s.db.C("registry_cleanups").Count(t.Context(), pgdoc.M{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	one, n, _ := s.image(repo, "", "1")
	multi := s.index(repo, "multi", map[string]int{one: n})
	back, _, _ := s.image(repo, "back", "2")
	needed, _, _ := s.image(repo, "needed", "3")
	for _, tag := range []string{"multi", "back", "needed"} {
		failing(tag)
	}
	s.retag(repo, back, "again")
	s.deployment("late", regHost+"/"+repo+"@"+needed, needed, "ACTIVE")
	if left() != 3 || !s.there(repo, multi) {
		t.Fatalf("%d images left to delete, want 3", left())
	}
	s.h.SyncRegistryUsage(t.Context())
	if s.there(repo, multi) || s.there(repo, one) || !s.there(repo, back) || !s.there(repo, needed) || left() != 0 {
		t.Errorf("after the next run: image %v, its part %v; one with a tag again %v, one that a function needs %v; %d left",
			s.there(repo, multi), s.there(repo, one), s.there(repo, back), s.there(repo, needed), left())
	}
	if code, body := s.do(sbxA, http.MethodDelete, "/project/pa/registry/tags?repository=app&tag=again", ""); code != http.StatusOK || left() != 0 {
		t.Errorf("an ordinary delete leaves %d records: %d %s", left(), code, body)
	}

	// A deletion of the project takes such an image too: no list names it any more.
	gone, _, _ := s.image(repo, "gone", "4")
	failing("gone")
	if _, err := s.db.C("project").SetByID(t.Context(), "pa", pgdoc.M{"status": project.StatusDeleteInProgress}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.h.TeardownProject(t.Context(), "pa"); err != nil || s.there(repo, gone) || left() != 0 {
		t.Errorf("after the project's deletion (%v): image there %v, %d left", err, s.there(repo, gone), left())
	}
}

// The usage is what the registry measured last. A project that has stored nothing has no row and is no error; a read that
// fails keeps the last value; a project the answer leaves out has emptied its part.
func TestRegistryUsage(t *testing.T) {
	s := newSiteRegistry(t)
	type view struct {
		Data struct {
			Host, Prefix, State string
			UsedBytes, QuotaGiB int64
			MeasuredAt          string
		}
	}
	read := func(proj, sub string) (v view) {
		t.Helper()
		if code := s.get(sub, "/project/"+proj+"/registry", &v); code != http.StatusOK {
			t.Fatalf("registry of %s: %d", proj, code)
		}
		return v
	}
	want := func(what string, used int64, measuredAt, state string) {
		t.Helper()
		if v := read("pa", sbxA).Data; v.UsedBytes != used || v.MeasuredAt != measuredAt || v.State != state || v.Host != regHost || v.Prefix != "pa" || v.QuotaGiB != 3 {
			t.Errorf("%s: %+v, want %d bytes of %s, %s", what, v, used, measuredAt, state)
		}
	}
	sync := func(usage string) {
		t.Helper()
		s.set(func() { s.usage = usage })
		s.h.SyncRegistryUsage(t.Context())
	}
	const at, later = "2026-12-24T10:00:00Z", "2026-12-24T10:05:00Z"

	sync("") // the registry has just started
	want("nothing measured yet", 0, "", "READY")

	mustInsert(t, s.db, "project", pgdoc.M{"_id": "pd", "name": "pd", "status": project.StatusDeleteInProgress, "services": []any{pgdoc.M{"serviceId": "reg"}}})
	mustInsert(t, s.db, "project", pgdoc.M{"_id": "pe", "name": "pe", "status": project.StatusEnabled, "services": []any{}})
	sync(`{"measuredAt":"` + at + `","projects":{"pa":5368709120,"pd":10,"pe":10,"nobody":10,"pb":0}}`)
	want("measured", 5<<30, at, "READY")
	if n, err := s.db.C("cloudResource").Count(t.Context(), pgdoc.M{"type": cloud.TypeRegistry}); err != nil || n != 1 {
		t.Fatalf("%d rows (%v), want the one of pa: not of a project that is being deleted, is not attached, does not exist or has nothing", n, err)
	}
	first := s.row("pa")
	if first.ProjectID != "pa" || first.Region != "az1" || first.CreatedAt == nil {
		t.Fatalf("row %+v", first)
	}

	for what, usage := range map[string]string{"an error": "", "something else": `{"ok":true}`, "no JSON": "<html>", "no list": `{"measuredAt":"` + later + `"}`} {
		sync(usage)
		want("after "+what, 5<<30, at, "READY")
	}
	s.set(func() { s.down = true })
	s.h.SyncRegistryUsage(t.Context())
	want("the registry is away", 5<<30, at, "UNAVAILABLE")
	s.set(func() { s.down = false })

	sync(`{"measuredAt":"` + later + `","projects":{}}`)
	want("emptied", 0, later, "READY")
	if row := s.row("pa"); row == nil || row.ID != first.ID || !row.CreatedAt.Equal(*first.CreatedAt) {
		t.Fatalf("the row is another one: %+v", row)
	}

	if _, err := s.db.C("project").PullFromArray(t.Context(), pgdoc.M{"_id": "pb"}, "services", pgdoc.M{"serviceId": "reg"}); err != nil {
		t.Fatal(err)
	}
	if code, body := s.do(sbxB, http.MethodGet, "/project/pb/registry", ""); code != http.StatusNotFound || !strings.Contains(body, "no container registry") {
		t.Errorf("a project that is not attached: %d %s", code, body)
	}
}

// The bill follows the measured size up and down on one line, writes off the time with nothing stored, and counts as
// something the project holds only while something is stored.
func TestRegistryBill(t *testing.T) {
	s := newSiteRegistry(t)
	ctx := t.Context()
	mustInsert(t, s.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	mustInsert(t, s.db, "pricePlan", pricing.PricePlan{ID: "pp", Enabled: true, AccessMode: pricing.AccessPublic})
	mustInsert(t, s.db, "pricePlanRule", pricing.PricePlanRule{ID: "r", PricePlanID: "pp", TimeUnit: pricing.TimeUnitHour, ResourceType: "registry",
		Prices: []pricing.PricePlanRulePrice{{AttributeName: "size_gb", Tiers: []pricing.PriceTier{{Value: dptr("0.01")}}}}})
	if _, err := s.db.C("billingProfile").SetByID(ctx, "bpa", pgdoc.M{"currency": "USD", "pricePlanConfig": pgdoc.M{"includePublicPricePlans": true}}, nil); err != nil {
		t.Fatal(err)
	}
	driver := billingjob.New(billingjob.Deps{DB: s.db, Billing: billing.NewRepo(s.db), ExternalServices: externalservice.NewService(externalservice.NewRepo(s.db), textcrypt.New("test-key")),
		Projects: s.projs, Orgs: org.NewRepo(s.db), Pricing: pricing.NewRepo(s.db), Engine: pricing.NewEngine(pricing.SystemClock()), Cloud: s.rows,
		Registry: map[string]billingresource.Provider{cloud.TypeRegistry: billingresource.NewRegistryProvider()}})
	start := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	total, hours := 0.0, 0
	measure := func(at time.Time, gib int64) {
		t.Helper()
		s.set(func() {
			s.usage = fmt.Sprintf(`{"measuredAt":%q,"projects":{"pa":%d}}`, at.Format(time.RFC3339), gib<<30)
		})
		s.h.SyncRegistryUsage(ctx)
	}
	size := func(gib int64) { measure(start.Add(time.Duration(hours)*time.Hour+time.Minute), gib) }
	size(100)
	if _, err := s.db.C("cloudResource").SetByID(ctx, s.row("pa").ID, pgdoc.M{"createdAt": start}, nil); err != nil {
		t.Fatal(err)
	}
	held := func() bool {
		t.Helper()
		mustInsert(t, s.db, "billingProfile", pgdoc.M{"_id": "new", "organizationId": "oa", "status": billing.StatusNew})
		defer func() { _, _ = s.db.C("billingProfile").DeleteByID(ctx, "new") }()
		_, err := s.h.HoldForOperatorMove(ctx, "pa", "new", "oa")
		if err != nil && !strings.Contains(err.Error(), "images in the container registry") {
			t.Fatal(err)
		}
		return err != nil
	}
	check := func(what string, want float64) {
		t.Helper()
		total += want
		var bills []pricing.Bill
		if err := s.db.C("bill").Find(ctx, pgdoc.M{"billingProfileId": "bpa"}, &bills); err != nil || len(bills) != 1 || len(bills[0].Items) != 1 {
			t.Fatalf("bills %+v (%v), want one line", bills, err)
		}
		if got := bills[0].Items[0].NetAmount.InexactFloat64(); fmt.Sprintf("%.4f", got) != fmt.Sprintf("%.4f", total) || bills[0].Items[0].Name != "Container registry" {
			t.Errorf("%s: %v %s, want %v", what, got, bills[0].Items[0].Name, total)
		}
	}
	run := func(gib int64, n int, want float64) {
		t.Helper()
		size(gib)
		for range n {
			hours++
			if err := driver.Charge(ctx, pricing.TimeUnitHour, start.Add(time.Duration(hours)*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		check(fmt.Sprintf("after %d hours at %d GB", n, gib), want)
	}
	run(100, 20, 20*100*0.01)
	if !held() {
		t.Error("a project with images moved to a profile that cannot pay")
	}
	run(1, 5, 5*1*0.01) // a month at 1 GB is less than what is billed already
	run(0, 10, 0)
	if held() {
		t.Error("an empty registry holds the project")
	}
	run(50, 2, 2*50*0.01) // not the ten empty hours

	// A price of zero is a price: the next one is not for the hours before it.
	price := func(v string) {
		t.Helper()
		if ok, err := s.db.C("pricePlanRule").SetByID(ctx, "r", pgdoc.M{"prices": []pricing.PricePlanRulePrice{{AttributeName: "size_gb", Tiers: []pricing.PriceTier{{Value: dptr(v)}}}}}, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	price("0")
	run(50, 2, 0)
	price("0.01")
	run(50, 1, 50*0.01)

	// Passes that come late, after the registry was empty for two hours and filled again: each is for the size of its hour.
	// So is one alone, for hours that no pass closed.
	at := func(h, m int) time.Time {
		return start.Add(time.Duration(hours+h)*time.Hour + time.Duration(m)*time.Minute)
	}
	late := func(what string, want float64, passes ...int) {
		t.Helper()
		measure(at(0, 1), 0)
		measure(at(0, 56), 0)
		measure(at(1, 56), 0)
		measure(at(2, 1), 100)
		for _, h := range passes {
			if err := driver.ChargeProfileByID(ctx, "bpa", pricing.TimeUnitHour, at(h, 0)); err != nil {
				t.Fatal(err)
			}
		}
		check(what, want)
		hours += passes[len(passes)-1]
	}
	late("three late passes", 100*0.01, 1, 2, 3)
	late("one pass for three hours", 100*0.01, 3)

	// Hours that no pass closed cost what was stored in them, also when it is gone by the next pass.
	measure(at(1, 30), 20)
	measure(at(3, 30), 0)
	hours += 5
	if err := driver.ChargeProfileByID(ctx, "bpa", pricing.TimeUnitHour, at(0, 0)); err != nil {
		t.Fatal(err)
	}
	check("a missed hour at 100 GB and two at 20", (100+20+20)*0.01)
	measure(at(0, 1), 100)

	// So is the last charge of a project that stopped, which its deletion makes later.
	stopped := at(0, 30)
	measure(at(1, 30), 0)
	p, err := s.projs.FindByID(ctx, "pa")
	if err != nil {
		t.Fatal(err)
	}
	p.BillingStoppedAt = &stopped
	if err := driver.ChargeStoppedProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	check("the hour the project stopped in", 100*0.01)

	// An external billing service is sent the line with the sizes before, like a bucket's.
	req, err := driver.ResolveByProfileID(ctx, "bpa", pricing.TimeUnitHour, at(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Services) == 0 || req.Services[0].ServiceID != "reg" || len(req.Services[0].Resources) != 1 {
		t.Fatalf("posted to the external billing service: %+v, want the registry's line", req.Services)
	}
	if r := req.Services[0].Resources[0]; r.ResourceType != "registry" || r.Values["size_gb"] != 100.0 || !r.VariableRate || len(r.Past) == 0 || r.NotEligibleForBilling {
		t.Errorf("posted to the external billing service: %+v", r)
	}
}

// A deletion takes the tokens, every image and the row that bills them. One that cannot reach the registry keeps the
// project and goes on at the next sweep. Another project's images stay.
func TestTeardownRemovesTheRegistrysImages(t *testing.T) {
	s := newSiteRegistry(t)
	ctx := t.Context()
	app, n, _ := s.image("pa/app", "v1", "1")
	s.retag("pa/app", app, "proxcloud-dep-1")
	part, partLen, _ := s.image("pa/app", "", "part")
	multi := s.index("pa/app", "multi", map[string]int{app: n, part: partLen})
	fn, _, _ := s.image("pa/functions/fn-1", "b", "2")
	s.image("pb/app", "v1", "1")
	s.set(func() { s.usage = `{"measuredAt":"2026-12-24T10:00:00Z","projects":{"pa":5,"pb":5}}` })
	s.h.SyncRegistryUsage(ctx)
	row := s.row("pa")
	s.mint(sbxA, "pa", `{"name":"ci"}`)
	if _, err := s.db.C("project").SetByID(ctx, "pa", pgdoc.M{"status": project.StatusDeleteInProgress, "billingStoppedAt": time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	status := func(want string) {
		t.Helper()
		var p pgdoc.M
		if _, err := s.db.C("project").Get(ctx, "pa", &p); err != nil || p["status"] != want {
			t.Fatalf("project is %v, want %s (%v)", p["status"], want, err)
		}
	}
	s.set(func() { s.down = true })
	if err := s.h.TeardownProject(ctx, "pa"); err == nil || !strings.Contains(err.Error(), "registry") {
		t.Fatalf("a teardown without the registry: %v", err)
	}
	status(project.StatusDeleteInProgress)
	if s.row("pa") == nil || !s.there("pa/app", "v1") {
		t.Fatal("the row went before the images")
	}
	if n, err := s.db.C("registry_tokens").Count(ctx, pgdoc.M{"projectId": "pa"}); err != nil || n != 0 {
		t.Fatalf("%d tokens are left (%v): they go first", n, err)
	}

	// A push with a pass from before the deletion ends after the images were listed. The project is not forgotten until no
	// such pass holds any more, and the sweep after that finds the image.
	s.set(func() { s.down = false })
	if _, err := s.db.C("project").SetByID(ctx, "pa", pgdoc.M{"scheduledForDeletionAt": time.Now().UTC().Add(-time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer // by the job: this wait is no error, which an operator would be called for every minute
	job := project.NewDeletionJob(s.projs, teardownDeleter(s.h.TeardownProject), slog.New(slog.NewTextHandler(&logged, nil)))
	if n, err := job.ExecuteAll(ctx); err != nil || n != 0 || s.there("pa/app", "v1") {
		t.Fatalf("a deletion that began just now ended (%d, %v), or left an image", n, err)
	}
	if !strings.Contains(logged.String(), "waits for the next sweep") || strings.Contains(logged.String(), "level=ERROR") {
		t.Errorf("the job's log of a project that waits: %s", logged.String())
	}
	status(project.StatusDeleteInProgress)
	late, _, _ := s.image("pa/late", "v1", "late")
	if _, err := s.db.C("project").SetByID(ctx, "pa", pgdoc.M{"billingStoppedAt": time.Now().Add(-registry.PassLifetime - 2*time.Minute)}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.h.TeardownProject(ctx, "pa"); err != nil {
		t.Fatal(err)
	}
	status(project.StatusDeleted)
	for _, ref := range [][2]string{{"pa/app", part}, {"pa/late", "v1"}, {"pa/late", late}, {"pa/app", "v1"}, {"pa/app", "proxcloud-dep-1"}, {"pa/app", multi}, {"pa/functions/fn-1", fn}} {
		if s.there(ref[0], ref[1]) {
			t.Errorf("%s %s is still there", ref[0], ref[1])
		}
	}
	if s.row("pa") != nil || !s.there("pb/app", "v1") || s.row("pb") == nil {
		t.Error("the project's row stays, or another project's image or row is gone")
	}
	if ok, err := s.db.C("cloudResourceHistory").Exists(ctx, pgdoc.M{"cloudResourceId": row.ID}); err != nil || !ok {
		t.Errorf("the row is not archived, so its last hours are never billed (%v)", err)
	}
	s.h.SyncRegistryUsage(ctx) // the registry still counts what its clean-up has not taken
	if s.row("pa") != nil {
		t.Error("the row of a deleted project came back")
	}
}
