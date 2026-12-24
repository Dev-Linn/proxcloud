package function

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeDigestResolver struct {
	calls     int
	repo, tag string
	digest    string
	err       error
}

func (r *fakeDigestResolver) Resolve(_ context.Context, repo, tag string) (string, error) {
	r.calls++
	r.repo, r.tag = repo, tag
	return r.digest, r.err
}

func TestTagSyncOptInAndRollback(t *testing.T) {
	old := "sha256:" + strings.Repeat("a", 64)
	next := "sha256:" + strings.Repeat("b", 64)
	const repo = "ghcr.io/acme/api"
	r := &fakeDigestResolver{digest: next}
	sync := TagSync{Resolver: r}
	state := TagFollowState{Image: repo + ":main"}
	check := func(want string, calls int) {
		t.Helper()
		got, err := sync.Reconcile(t.Context(), state)
		if err != nil || got != want || r.calls != calls {
			t.Fatalf("got (%q, %v), reads %d; want %q, reads %d", got, err, r.calls, want, calls)
		}
	}
	check("", 0)
	if state.PauseOnRollback() != state {
		t.Fatal("rollback changed a function that does not follow")
	}
	state.Follow = &ImageFollow{Tag: "main"}
	check(repo+"@"+next, 1)
	// A proposal is not a deployment. A refusal must not consume the change.
	check(repo+"@"+next, 2)
	state.Image = repo + "@" + next
	// Repeated observations of the deployed index are stable.
	check("", 3)
	check("", 4)
	state.Image = repo + "@" + old
	paused := state.PauseOnRollback()
	if state.Paused || !paused.Paused || paused.Follow != state.Follow || paused.Image != state.Image {
		t.Fatalf("rollback: before %+v, after %+v", state, paused)
	}
	state = paused
	check("", 4)
	state.Paused = false
	check(repo+"@"+next, 5)
}

func TestTagSyncRepositories(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	for _, tc := range []struct{ image, repo string }{
		{"ghcr.io/acme/api:1", "ghcr.io/acme/api"},
		{"docker.io/nginx", "docker.io/library/nginx"},
		{"quay.io/org/nested/app:v2", "quay.io/org/nested/app"},
	} {
		r := &fakeDigestResolver{digest: digest}
		sync := TagSync{Resolver: r}
		s := TagFollowState{Image: tc.image, Follow: &ImageFollow{Tag: "Release_2.0"}}
		got, err := sync.Reconcile(t.Context(), s)
		if err != nil || got != tc.repo+"@"+digest || r.repo != tc.repo || r.tag != "Release_2.0" || r.calls != 1 {
			t.Fatalf("%s: got (%q, %v), resolver %+v", tc.image, got, err, r)
		}
		s.Image = got
		if got, err := sync.Reconcile(t.Context(), s); got != "" || err != nil || r.calls != 2 {
			t.Fatalf("%s: unchanged digest: got (%q, %v), reads %d", tc.image, got, err, r.calls)
		}
	}
}

func TestTagSyncRefusesBeforeRead(t *testing.T) {
	r := &fakeDigestResolver{}
	sync := TagSync{Resolver: r}
	const image = "ghcr.io/acme/app:main"
	refuse := func(image, tag string) {
		t.Helper()
		s := TagFollowState{Image: image, Follow: &ImageFollow{Tag: tag}}
		if got, err := sync.Reconcile(t.Context(), s); err == nil || got != "" || r.calls != 0 {
			t.Fatalf("%q, %q: got (%q, %v), reads %d", image, tag, got, err, r.calls)
		}
	}
	for _, bad := range []string{
		"", "nginx", "org/app:main", "index.docker.io/org/app", "ghcr.io", "ghcr.io/", "ghcr.io//app",
		"ghcr.io.example.org/app", "evilghcr.io/app", "ghcr.io:443/app", "ghcr.io@other.example/app",
		"https://ghcr.io/org/app", "localhost/app", "127.0.0.1/app", "ghcr.io/org/../app", "ghcr.io/app@sha256:bad",
	} {
		refuse(bad, "main")
	}
	for _, bad := range []string{"", " main", ".tag", "../tag", "foo:bar", "main@sha256:bad", strings.Repeat("x", 129)} {
		refuse(image, bad)
	}
	s := TagFollowState{Image: image, Follow: &ImageFollow{Tag: "main"}}
	if got, err := (TagSync{}).Reconcile(t.Context(), s); got != "" || err == nil {
		t.Fatalf("missing resolver: got (%q, %v)", got, err)
	}
	sync.AllowedHosts = []string{}
	refuse(image, "main")
	sync.AllowedHosts = []string{"quay.io", "other.example"}
	refuse(image, "main")
	refuse("other.example/org/app", "main")
}

func TestTagSyncReadFailureChangesNothing(t *testing.T) {
	old := "sha256:" + strings.Repeat("0", 64)
	next := "sha256:" + strings.Repeat("1", 64)
	state := TagFollowState{Image: "ghcr.io/org/app@" + old, Follow: &ImageFollow{Tag: "main"}}
	readErr := errors.New("manifest unavailable")
	for _, tc := range []struct {
		digest string
		err    error
	}{
		{next, readErr}, {"", nil}, {next + "\n", nil}, {next[:len(next)-1], nil},
		{"sha256:" + strings.Repeat("G", 64), nil}, {"other@" + next, nil}, {"sha512:" + strings.Repeat("0", 128), nil},
	} {
		r := &fakeDigestResolver{digest: tc.digest, err: tc.err}
		sync := TagSync{Resolver: r}
		got, err := sync.Reconcile(t.Context(), state)
		if got != "" || err == nil || (tc.err != nil && !errors.Is(err, tc.err)) || r.calls != 1 {
			t.Fatalf("bad read %+v: got (%q, %v), reads %d", tc, got, err, r.calls)
		}
		r.digest, r.err = next, nil
		if got, err := sync.Reconcile(t.Context(), state); err != nil || got != "ghcr.io/org/app@"+next || r.calls != 2 || r.tag != "main" {
			t.Fatalf("after bad read: got (%q, %v), resolver %+v", got, err, r)
		}
	}
}

// What a member may choose is what the job would read: the same rules, and words that say what to do.
func TestCheckFollow(t *testing.T) {
	for image, ok := range map[string]bool{
		"ghcr.io/acme/api:1": true, "docker.io/nginx": true, "quay.io/org/nested/app@sha256:" + strings.Repeat("a", 64): true,
		"nginx:1": false, "acme/api": false, "registry.example.com/acme/api:1": false, "GHCR.io/acme/api": false, "ghcr.io.example.com/a": false, "ghcr.io/": false,
	} {
		if err := CheckFollowImage(image); (err == nil) != ok || (err != nil && !strings.HasPrefix(err.Error(), "imageFollow")) {
			t.Errorf("%s: %v, want ok %t", image, err, ok)
		}
	}
	for tag, ok := range map[string]bool{
		"main": true, "Release_2.0-rc.1": true, strings.Repeat("x", 128): true,
		"": false, "a:b": false, "a/b": false, ".a": false, "main\n": false, "main ": false, "@sha256": false, strings.Repeat("x", 129): false,
	} {
		if err := CheckFollowTag(tag); (err == nil) != ok {
			t.Errorf("%q: %v, want ok %t", tag, err, ok)
		}
	}
}
