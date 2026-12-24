//go:build integration

package project

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// A member chooses a tag with an update. Nothing is deployed by it; the job then rolls the tag's image out, and the
// function shows the choice until it is paused or taken back.
func TestFunctionImageFollowRoute(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	id := e.ready(`{"name":"api","image":"` + repo + `:main"}`)
	path := "/project/p/functions/" + id
	e.reg.digests[repo+":main"] = scanDigest("1")
	patch := func(body string) map[string]any {
		t.Helper()
		code, v := e.call("owner-p", "PATCH", path, body)
		if code != 200 {
			t.Fatalf("%s: %d %v", body, code, v)
		}
		return v
	}
	shown := func(v map[string]any, tag string, paused bool) {
		t.Helper()
		if f, _ := v["imageFollow"].(map[string]any); len(f) != 2 || f["tag"] != tag || f["paused"] != paused {
			t.Fatalf("the function shows %v, want %s (paused %t)", v["imageFollow"], tag, paused)
		}
	}

	if reads := e.run(); len(reads) != 0 {
		t.Fatalf("read %v before anybody chose", reads)
	}
	shown(patch(`{"imageFollow":{"tag":"main"}}`), "main", false)
	first := e.fn(id).ImageFollow.Revision
	if first == "" || len(e.deployments(id)) != 1 || e.fn(id).DeployingID != "" {
		t.Fatalf("the choice alone: %+v, %d deployments", e.fn(id).ImageFollow, len(e.deployments(id)))
	}
	if e.run(); e.fn(id).DeployingID == "" || !e.settle(id, false) || e.fn(id).Image != repo+"@"+scanDigest("1") {
		t.Fatalf("the job did not roll the tag out: %+v", e.fn(id))
	}
	// Every other update goes on beside it: one that deploys, and one that does not.
	patch(`{"env":{"A":"1"},"idleSeconds":120}`)
	if !e.settle(id, false) || e.fn(id).ImageFollow.Revision != first {
		t.Fatalf("another update changed the choice: %+v", e.fn(id).ImageFollow)
	}

	shown(patch(`{"imageFollow":{"tag":"main","paused":true}}`), "main", true)
	e.reg.digests[repo+":main"] = scanDigest("2")
	if reads := e.run(); len(reads) != 0 {
		t.Fatalf("read %v while paused", reads)
	}
	// A pause leaves the image to the member, and says nothing of the tag.
	patch(`{"image":"` + repo + `:mine"}`)
	if !e.settle(id, false) || e.fn(id).Image != repo+":mine" || !e.fn(id).ImageFollow.Paused {
		t.Fatalf("an image of the member's own while paused: %+v", e.fn(id))
	}
	patch(`{"imageFollow":{"tag":"main"}}`)
	if e.fn(id).ImageFollow.Revision == first {
		t.Fatal("resuming kept the old revision")
	}
	if e.run(); e.fn(id).DeployingID == "" {
		t.Fatal("not followed after the resume")
	}
	// Stopping is always taken, during a rollout too, and leaves nothing behind.
	if v := patch(`{"imageFollow":null}`); v["imageFollow"] != nil || e.fn(id).ImageFollow != nil {
		t.Fatalf("still shown after null: %v", v["imageFollow"])
	}
	if !e.settle(id, false) || e.fn(id).Image != repo+"@"+scanDigest("2") {
		t.Fatalf("the rollout that had begun: %+v", e.fn(id))
	}

	// Each choice is audited with the tag, never with its revision.
	metas := e.choices(4)
	tags := map[any]int{}
	for _, m := range metas {
		f, _ := m["imageFollow"].(map[string]any)
		if tags[f["tag"]]++; f["revision"] != nil {
			t.Errorf("the revision in an audit event: %v", m)
		}
	}
	if len(metas) != 4 || tags["main"] != 3 || tags[nil] != 1 {
		t.Fatalf("audit events of the choices: %v", metas)
	}
}

// choices are the audit events of the choices, once there are want of them (they are written behind the answer).
func (e *scanEnv) choices(want int) (metas []map[string]any) {
	e.t.Helper()
	for range 50 {
		var events []map[string]any
		if err := e.db.C("auditEvent").Find(e.ctx, pgdoc.M{}, &events); err != nil {
			e.t.Fatal(err)
		}
		metas = nil
		for _, ev := range events {
			if meta, _ := ev["resourceMetadata"].(map[string]any); meta["verb"] == "SET_IMAGE_FOLLOW" {
				metas = append(metas, meta)
			}
		}
		if len(metas) >= want {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return metas
}

// The tag that is followed decides what runs, not the one the function was deployed by: also where both name the same
// image when the choice is made.
func TestFunctionImageFollowPinsTheServingImage(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	id := e.ready(`{"name":"api","image":"` + repo + `:main"}`)
	dep := e.deployments(id)[0]
	if ok, err := e.h.fnDeps.SetByID(e.ctx, dep.ID, pgdoc.M{"imageDigest": scanDigest("1")}, nil); err != nil || !ok {
		t.Fatal("record what the instance ran", err)
	}
	e.reg.digests[repo+":main"], e.reg.digests[repo+":stable"] = scanDigest("1"), scanDigest("1")
	if code, body := e.raw("owner-p", "PATCH", "/project/p/functions/"+id, `{"imageFollow":{"tag":"stable"}}`); code != 200 {
		t.Fatal(code, body)
	}
	pin := repo + "@" + scanDigest("1")
	if e.run(); e.fn(id).DeployingID == "" || !e.settle(id, false) || e.fn(id).Image != pin {
		t.Fatalf("still deployed by the other tag: %s", e.fn(id).Image)
	}
	// Only the first tag moves: a cold start pulls what the Deployment names, and that is the pin.
	e.reg.digests[repo+":main"] = scanDigest("2")
	e.ahead += time.Hour
	if reads := e.run(); len(reads) != 1 || reads[0] != repo+":stable" || len(e.deployments(id)) != 2 {
		t.Fatalf("read %v, %d deployments", reads, len(e.deployments(id)))
	}
	if got := depImage(e.cluster.get("fn-p", id)); got != pin {
		t.Fatalf("a cold start pulls %s", got)
	}
}

// An update that fails after its claim leaves what the claim stored. That is a pause or a stop, on record and audited,
// and never a tag that begins to be followed.
func TestFunctionImageFollowFailedDeployment(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	id := e.ready(`{"name":"api","image":"` + repo + `:main"}`)
	path := "/project/p/functions/" + id
	e.reg.digests[repo+":main"] = scanDigest("1")
	broken := func(status int) {
		e.cluster.failOnce = map[string]error{"ApplyCR": &kamajik8s.APIError{Status: status, Message: "not applied"}}
	}
	broken(http.StatusInternalServerError)
	if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":{"tag":"main"},"env":{"A":"1"}}`); code != 400 {
		t.Fatalf("follow with a change that deploys: %d %s", code, body)
	}
	if reads := e.run(); e.fn(id).ImageFollow != nil || len(reads) != 0 || len(e.deployments(id)) != 1 {
		t.Fatalf("a refused update is followed: %+v, read %v", e.fn(id).ImageFollow, reads)
	}
	e.cluster.failOnce = nil

	audits := 0
	// The answer's code does not say whether the claim was made: the cluster's refusal can be a 400 too.
	for stop, status := range map[string][2]int{`{"tag":"main","paused":true}`: {http.StatusInternalServerError, 503}, `null`: {http.StatusUnprocessableEntity, 400}} {
		if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":{"tag":"main"}}`); code != 200 {
			t.Fatal(code, body)
		}
		broken(status[0])
		if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":`+stop+`,"image":"`+repo+`:mine"}`); code != status[1] {
			t.Fatalf("%s with an apply the cluster refuses: %d %s", stop, code, body)
		}
		if fn := e.fn(id); fn.ImageFollow.active() || (fn.ImageFollow == nil) != (stop == "null") || fn.Image != repo+":main" || fn.DeployingID != "" {
			t.Fatalf("%s: %+v", stop, fn)
		}
		if audits += 2; len(e.choices(audits)) != audits {
			t.Fatalf("%s: %d audit events, want %d", stop, len(e.choices(audits)), audits)
		}
		e.ahead += time.Hour
		if reads := e.run(); len(reads) != 0 {
			t.Fatalf("%s: read %v", stop, reads)
		}
	}
}

// A pause or a stop that comes with a change that deploys is refused with it: until a deployment is claimed nothing is
// stored or audited, and the tag is still followed. Alone it is taken in the same state.
func TestFunctionImageFollowStopRefused(t *testing.T) {
	e := newScanEnv(t)
	id := e.follows("api", "ghcr.io/example/app", "main")
	path := "/project/p/functions/" + id
	gate := func(ok bool) {
		e.gates = []sandbox.Gate{{Name: "test", OK: ok}}
		e.set(nil) // clear the cached verdict
	}
	field := func(set pgdoc.M, unset ...string) {
		t.Helper()
		if _, err := e.h.fns.SetByID(e.ctx, id, set, unset); err != nil {
			t.Fatal(err)
		}
	}
	audits := 0
	for _, tc := range []struct {
		name        string
		code        int
		begin, over func()
	}{
		{"during a rollout", 409, func() { field(pgdoc.M{"deployingId": "other"}) }, func() { field(nil, "deployingId") }},
		{"suspended", 409, func() { field(pgdoc.M{"suspended": true}) }, func() { field(nil, "suspended") }},
		{"the usage gate is shut", 503, func() { gate(false) }, func() { gate(true) }},
	} {
		tc.begin()
		for _, stop := range []string{`{"tag":"main","paused":true}`, `null`} {
			field(pgdoc.M{"imageFollow": pgdoc.M{"tag": "main", "revision": "r1"}})
			before := e.snapshot()
			for _, change := range []string{`"image":"ghcr.io/example/app:mine"`, `"env":{"A":"1"}`} {
				if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":`+stop+`,`+change+`}`); code != tc.code || !e.fn(id).ImageFollow.active() || e.snapshot() != before {
					t.Errorf("%s: %s with %s: %d %s, want %d and no change", tc.name, stop, change, code, body, tc.code)
				}
			}
			if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":`+stop+`}`); code != 200 || e.fn(id).ImageFollow.active() {
				t.Errorf("%s: %s alone: %d %s", tc.name, stop, code, body)
			}
			audits++
		}
		tc.over()
	}
	e.choices(audits)
	time.Sleep(300 * time.Millisecond) // the events are written behind the answer: one too many would come now
	if got := len(e.choices(audits)); got != audits || len(e.deployments(id)) != 1 {
		t.Errorf("%d audit events, want %d; %d deployments, want 1", got, audits, len(e.deployments(id)))
	}
}

// What the route refuses changes nothing. The tag decides the image while it is followed, so another image or
// credentials come only with a pause or a stop.
func TestFunctionImageFollowRefusals(t *testing.T) {
	e := newScanEnv(t)
	const base = "/project/p/functions"
	public := e.ready(`{"name":"public","image":"ghcr.io/example/app:main"}`)
	follows := e.follows("follows", "ghcr.io/example/app", "main")
	short := e.ready(`{"name":"short","image":"nginx:1"}`)
	other := e.ready(`{"name":"other","image":"registry.example.com/acme/app:1"}`)
	private := e.ready(`{"name":"private","image":"ghcr.io/example/app:main","registryAuth":{"username":"u","password":"p"}}`)
	const creds = `"registryAuth":{"username":"u","password":"p"}`
	for _, tc := range []struct {
		id, body string
		code     int
		say      string
	}{
		{public, `{"imageFollow":{}}`, 400, "imageFollow.tag must be"},
		{public, `{"imageFollow":{"tag":"a:b"}}`, 400, "imageFollow.tag must be"},
		{public, `{"imageFollow":{"tag":"a b","paused":true}}`, 400, "imageFollow.tag must be"},
		{public, `{"imageFollow":"main"}`, 400, "must be {tag, paused} or null"},
		{public, `{"imageFollow":{"tag":"main","repository":"ghcr.io/other/app"}}`, 400, "must be {tag, paused} or null"},
		{public, `{"imageFollow":{"tag":"main","paused":null}}`, 400, "must be {tag, paused} or null"},
		{public, `{"imageFollow":{"tag":"main","paused":true,"paused":false}}`, 400, "must be {tag, paused} or null"},
		{public, `{"imageFollow":{"tag":"main","paused":"no"}}`, 400, "must be {tag, paused} or null"},
		{public, `{"imageFollow":{"tag":"main"},"image":"ghcr.io/example/other:main"}`, 400, "not the image the function has now"},
		{public, `{"imageFollow":{"tag":"main"},"env":{"A":"1"}}`, 400, "a request of its own"},
		{public, `{"imageFollow":{"tag":"main"},` + creds + `}`, 400, "read without credentials"},
		{short, `{"imageFollow":{"tag":"1"}}`, 400, "names docker.io, ghcr.io, quay.io"},
		{other, `{"imageFollow":{"tag":"1"}}`, 400, "names docker.io, ghcr.io, quay.io"},
		{private, `{"imageFollow":{"tag":"main"}}`, 400, "read without credentials"},
		{private, `{"imageFollow":{"tag":"main"},"registryAuth":null}`, 400, "read without credentials"},
		{follows, `{"image":"ghcr.io/example/app:mine"}`, 400, "a followed tag decides the image"},
		{follows, `{` + creds + `}`, 400, "read without credentials"},
	} {
		before := e.snapshot()
		code, body := e.raw("owner-p", "PATCH", base+"/"+tc.id, tc.body)
		if code != tc.code || !strings.Contains(body, tc.say) || e.snapshot() != before {
			t.Errorf("%s: %d %s, want %d %q and no change", tc.body, code, body, tc.code, tc.say)
		}
	}
	if code, body := e.raw("owner-p", "POST", base, `{"name":"new","image":"ghcr.io/example/app:main","imageFollow":{"tag":"main"}}`); code != 400 || !strings.Contains(body, "imageFollow: unknown field") {
		t.Errorf("a create with a followed tag: %d %s", code, body)
	}
	// The same image again is no other image.
	if code, body := e.raw("owner-p", "PATCH", base+"/"+follows, `{"image":"ghcr.io/example/app:main","idleSeconds":120}`); code != 200 {
		t.Errorf("the image it has: %d %s", code, body)
	}

	// While a rollout is in progress nobody knows what will serve: a tag cannot be chosen, only paused or left.
	if code, _ := e.call("owner-p", "PATCH", base+"/"+public, `{"image":"registry.example.com/acme/app:1"}`); code != 200 {
		t.Fatal("deploy another image")
	}
	if code, body := e.raw("owner-p", "PATCH", base+"/"+public, `{"imageFollow":{"tag":"main"}}`); code != 409 || e.fn(public).ImageFollow != nil {
		t.Errorf("chosen during a rollout: %d %s", code, body)
	}
	if code, body := e.raw("owner-p", "PATCH", base+"/"+public, `{"imageFollow":{"tag":"main","paused":true}}`); code != 200 {
		t.Errorf("paused during a rollout: %d %s", code, body)
	}
	// Nor before anything ever served.
	never := e.create(`{"name":"never","image":"bad:1"}`)
	if !e.settle(never, true) || e.fn(never).CurrentDeploymentID != "" {
		t.Fatal("the first deployment did not fail")
	}
	if code, body := e.raw("owner-p", "PATCH", base+"/"+never, `{"imageFollow":{"tag":"main"}}`); code != 409 || !strings.Contains(body, "no working deployment") {
		t.Errorf("chosen before anything served: %d %s", code, body)
	}
	// A pause or a stop does not try the deployment that failed again, and needs nothing a deployment needs.
	e.gates = []sandbox.Gate{{Name: "test", OK: false}}
	e.set(nil) // clear the cached verdict
	for _, choice := range []string{`{"tag":"main","paused":true}`, `null`} {
		if code, body := e.raw("owner-p", "PATCH", base+"/"+never, `{"imageFollow":`+choice+`}`); code != 200 || len(e.deployments(never)) != 1 || e.fn(never).Instances != 0 {
			t.Errorf("%s after a failed first deployment: %d %s, %d deployments", choice, code, body, len(e.deployments(never)))
		}
	}
	e.gates = []sandbox.Gate{{Name: "test", OK: true}}
	e.set(nil)
	if code, body := e.raw("owner-p", "PATCH", base+"/"+never, `{}`); code != 200 || len(e.deployments(never)) != 2 {
		t.Errorf("an empty update no longer tries again: %d %s", code, body)
	}
}

// An update is decided on a copy read before its transaction. What changed since is seen there: no tag is chosen for a
// deployment that no longer serves, and no image is brought past a tag chosen meanwhile.
func TestFunctionImageFollowRecheck(t *testing.T) {
	e := newScanEnv(t)
	id := e.ready(`{"name":"api","image":"ghcr.io/example/app:main"}`)
	read := e.fn(id)
	choice := &functionImageFollow{ImageFollow: function.ImageFollow{Tag: "main"}, Revision: "r1"}
	paused := &functionImageFollow{ImageFollow: function.ImageFollow{Tag: "main"}, Revision: "r2", Paused: true}
	check := func(next *functionImageFollow, chosen bool, want error) {
		t.Helper()
		err := e.db.WithTx(e.ctx, func(tc context.Context) error { return e.h.recheckFollow(tc, &read, next, chosen) })
		if !errors.Is(err, want) || (want == nil) != (err == nil) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	check(choice, true, nil)
	check(read.ImageFollow, false, nil)

	if code, _ := e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"imageFollow":{"tag":"main"}}`); code != 200 {
		t.Fatal("choose a tag")
	}
	check(read.ImageFollow, false, errFollowMoved) // read as following nothing: another image would now be undone
	check(choice, true, errFollowMoved)            // nor is the other member's choice overwritten unseen
	check(nil, true, nil)

	if code, _ := e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"env":{"A":"1"}}`); code != 200 {
		t.Fatal("deploy")
	}
	check(choice, true, errFunctionBusy) // claimed since
	check(paused, true, nil)
	if !e.settle(id, false) {
		t.Fatal("settle")
	}
	check(choice, true, errFunctionBusy) // and settled since: another deployment serves
}

// The same through the route: something else happens after an update read the function and before its transaction.
func TestFunctionImageFollowRace(t *testing.T) {
	e := newScanEnv(t)
	id := e.ready(`{"name":"api","image":"ghcr.io/example/app:main"}`)
	path := "/project/p/functions/" + id

	// A tag is chosen under an update that brings another image: the job would undo that image.
	e.cluster.afterQuota = func() {
		if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":{"tag":"main"}}`); code != 200 {
			t.Errorf("choose a tag meanwhile: %d %s", code, body)
		}
	}
	if code, body := e.raw("owner-p", "PATCH", path, `{"image":"ghcr.io/example/app:mine"}`); code != 409 || !strings.Contains(body, "changed meanwhile") {
		t.Fatalf("an image past a tag chosen meanwhile: %d %s", code, body)
	}
	if fn := e.fn(id); fn.DeployingID != "" || !fn.ImageFollow.active() || len(e.deployments(id)) != 1 {
		t.Fatalf("the refused update left %+v", fn)
	}

	// A rollout is claimed under an update that chooses a tag and deploys nothing (a higher cap asks the gates).
	if code, _ := e.call("owner-p", "PATCH", path, `{"imageFollow":null}`); code != 200 {
		t.Fatal("stop following")
	}
	e.h.SetSandboxGates(func(context.Context, *externalservice.ExternalService) []sandbox.Gate {
		if _, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"deployingId": "other"}, nil); err != nil {
			t.Error(err)
		}
		return e.gates
	})
	e.set(nil) // clear the cached verdict
	if code, body := e.raw("owner-p", "PATCH", path, `{"imageFollow":{"tag":"main"},"maxInstances":2}`); code != 409 || e.fn(id).DeployingID != "other" {
		t.Fatalf("a tag chosen past a claim: %d %s", code, body)
	}
	if fn := e.fn(id); fn.ImageFollow != nil || fn.MaxInstances != 1 {
		t.Fatalf("the refused update left %+v", fn)
	}
}
