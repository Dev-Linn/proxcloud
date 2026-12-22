//go:build integration

package project

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// scanRegistry answers by "repository:tag"; what it is not told of does not exist.
type scanRegistry struct {
	mu      sync.Mutex
	digests map[string]string
	fail    map[string]error
	reads   []string
	wait    chan struct{} // when set, a read says so on it and waits for it
}

func (r *scanRegistry) Resolve(_ context.Context, repository, tag string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := repository + ":" + tag
	r.reads = append(r.reads, key)
	if r.wait != nil {
		r.wait <- struct{}{}
		<-r.wait
	}
	if err := r.fail[key]; err != nil {
		return "", err
	}
	if d := r.digests[key]; d != "" {
		return d, nil
	}
	return "", errors.New("no such tag")
}

// took are the images read since the last call.
func (r *scanRegistry) took() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	reads := r.reads
	r.reads = nil
	return reads
}

func scanDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

type scanEnv struct {
	*fnEnv
	reg   *scanRegistry
	scan  *FunctionFollowScan
	ahead time.Duration // how far the portal's clock is ahead of the deployments
}

func newScanEnv(t *testing.T) *scanEnv {
	t.Helper()
	e := &scanEnv{fnEnv: newFnEnv(t), reg: &scanRegistry{digests: map[string]string{}, fail: map[string]error{}}, ahead: time.Hour}
	e.h.fnClock = func() time.Time { return time.Now().Add(e.ahead) }
	e.scan = e.h.NewFunctionFollowScan(e.reg)
	e.set(map[string]any{"maxFunctions": 10, "projectQuota": map[string]any{"functions": 10, "vcpus": 40}})
	return e
}

// follows makes a function that serves image and follows its tag.
func (e *scanEnv) follows(name, repo, tag string) string {
	e.t.Helper()
	id := e.ready(fmt.Sprintf(`{"name":%q,"image":"%s:%s"}`, name, repo, tag))
	if ok, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"imageFollow": pgdoc.M{"tag": tag, "revision": "r1"}}, nil); err != nil || !ok {
		e.t.Fatal("could not seed follow state", err)
	}
	return id
}

// many makes functions that follow ghcr.io/example/app-0 up to app-<images-1>, one each. By id app-1 is the first and
// app-0 the last.
func (e *scanEnv) many(images int) {
	e.t.Helper()
	base := e.follows("base", "ghcr.io/example/app-0", "main")
	fn, dep := e.fn(base), e.deployments(base)[0]
	for i := 1; i < images; i++ { // records are enough: nothing is deployed here
		f, d := fn, dep
		f.ID, f.Name, f.Host = fmt.Sprintf("fn-%016x", i), fmt.Sprintf("f%d", i), fmt.Sprintf("h%d", i)
		d.ID, d.FunctionID = pgdoc.NewID(), f.ID
		f.Image = fmt.Sprintf("ghcr.io/example/app-%d:main", i)
		d.Image, f.CurrentDeploymentID = f.Image, d.ID
		if err := errors.Join(e.h.fns.Upsert(e.ctx, f.ID, &f), e.h.fnDeps.Upsert(e.ctx, d.ID, &d)); err != nil {
			e.t.Fatal(err)
		}
	}
}

// run is one pass, and the images it read.
func (e *scanEnv) run() []string {
	e.scan.Run(e.ctx)
	return e.reg.took()
}

func TestFunctionFollowScanRollsOut(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	a, b, other := e.follows("a", repo, "main"), e.follows("b", repo, "main"), e.ready(`{"name":"c","image":"`+repo+`:main"}`)
	e.reg.digests[repo+":main"] = scanDigest("1")
	if reads := e.run(); !reflect.DeepEqual(reads, []string{repo + ":main"}) {
		t.Fatalf("one image followed twice was read as %v", reads)
	}
	pin := repo + "@" + scanDigest("1")
	for _, id := range []string{a, b} {
		if fn := e.fn(id); fn.DeployingID == "" || fn.Image != repo+":main" {
			t.Fatalf("no rollout beside the serving image: %+v", fn)
		}
	}
	if reads := e.run(); len(reads) != 0 {
		t.Fatalf("read %v while both roll out", reads)
	}
	for _, id := range []string{a, b} {
		if !e.settle(id, false) || e.fn(id).Image != pin || len(e.deployments(id)) != 2 {
			t.Fatalf("not serving the pin: %+v", e.fn(id))
		}
	}
	// The tag did not move: read again, nothing deployed.
	if reads := e.run(); len(reads) != 1 || len(e.deployments(a)) != 2 || len(e.deployments(b)) != 2 {
		t.Fatalf("an unmoved tag: read %v", reads)
	}
	if len(e.deployments(other)) != 1 || e.fn(other).Image != repo+":main" {
		t.Fatal("a function that follows nothing was deployed")
	}
	// It moves again right after a deployment: not before followMinInterval is over.
	e.reg.digests[repo+":main"] = scanDigest("2")
	e.ahead = followMinInterval - time.Minute
	if reads := e.run(); len(reads) != 0 || len(e.deployments(a)) != 2 {
		t.Fatalf("a rollout within the least interval: read %v", reads)
	}
	e.ahead = followMinInterval
	if e.run(); e.fn(a).DeployingID == "" || !e.settle(a, false) || e.fn(a).Image != repo+"@"+scanDigest("2") {
		t.Fatal("the second move was not deployed")
	}
}

// Where nothing is followed, or may be, no registry is asked and nothing is written.
func TestFunctionFollowScanReadsNothing(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	e.reg.digests[repo+":main"] = scanDigest("1")
	e.ready(`{"name":"plain","image":"` + repo + `:main"}`)
	private := e.ready(`{"name":"private","image":"` + repo + `:main","registryAuth":{"server":"ghcr.io","username":"u","password":"p"}}`)
	paused := e.follows("paused", repo, "main")
	e.follows("elsewhere", "registry.example.test/app", "main") // not a registry that can be followed
	set := func(id string, m pgdoc.M) {
		t.Helper()
		if ok, err := e.h.fns.SetByID(e.ctx, id, m, nil); err != nil || !ok {
			t.Fatal(err)
		}
	}
	set(private, pgdoc.M{"imageFollow": pgdoc.M{"tag": "main", "revision": "r1"}})
	set(paused, pgdoc.M{"imageFollow.paused": true})
	before := e.records()
	if reads := e.run(); len(reads) != 0 || !reflect.DeepEqual(before, e.records()) {
		t.Fatalf("read %v", reads)
	}
	// Credentials that come between the list and the claim stop it there.
	fn := e.fn(private)
	if _, ok := fn.tagFollowTarget(&e.deployments(private)[0]); ok {
		t.Fatal("a function with registry credentials can be followed")
	}
}

func TestFunctionFollowScanFailedReadChangesNothing(t *testing.T) {
	e := newScanEnv(t)
	gone, ok, down := "docker.io/example/gone", "docker.io/example/ok", "quay.io/example/down"
	ids := []string{e.follows("gone", gone, "main"), e.follows("down", down, "main")}
	good := e.follows("good", ok, "main")
	e.reg.digests[ok+":main"] = scanDigest("1")
	e.reg.fail[down+":main"] = &function.RegistryUnavailable{Reason: "status 503"}
	want := e.fn(ids[1])
	if reads := e.run(); len(reads) != 3 {
		t.Fatalf("read %v", reads)
	}
	for _, id := range ids {
		if fn := e.fn(id); fn.DeployingID != "" || fn.LastError != "" || len(e.deployments(id)) != 1 {
			t.Fatalf("a failed read changed the function: %+v", fn)
		}
	}
	if !reflect.DeepEqual(want, e.fn(ids[1])) || e.fn(good).DeployingID == "" {
		t.Fatal("a failed read wrote the record, or stopped another function of a registry that answers")
	}
	// Only the registry that failed is left alone, twice as long the second time.
	quay := func() bool {
		for _, read := range e.run() {
			if read == down+":main" {
				return true
			}
		}
		return false
	}
	if quay() {
		t.Fatal("asked a registry again that had just failed")
	}
	e.ahead += followFirstPause + time.Second
	if !quay() {
		t.Fatal("the pause did not end")
	}
	e.ahead += followFirstPause + time.Second
	if quay() {
		t.Fatal("the second pause was no longer than the first")
	}
	// It names a time itself.
	e.reg.fail[down+":main"] = &function.RegistryUnavailable{RetryAfter: 50 * time.Minute}
	e.ahead += followFirstPause
	if !quay() {
		t.Fatal("the second pause did not end")
	}
	e.ahead += 49 * time.Minute
	if quay() {
		t.Fatal("asked before the time the registry named")
	}
	delete(e.reg.fail, down+":main")
	e.reg.digests[down+":main"] = scanDigest("2")
	e.ahead += 2 * time.Minute
	if !quay() || e.fn(ids[1]).DeployingID == "" || e.scan.hosts["quay.io"].failures != 0 {
		t.Fatal("the registry is back and the function was not deployed")
	}
}

// A run is bounded, and what it did not get to comes first in the next one: also behind an image that a registry
// fails on every time.
func TestFunctionFollowScanBounded(t *testing.T) {
	e := newScanEnv(t)
	const images = followReads + 5
	e.many(images)
	all := map[string]int{}
	count := func(reads []string) int {
		for _, r := range reads {
			all[r]++
		}
		return len(reads)
	}
	if first, second := count(e.run()), count(e.run()); first != followReads || second != 5 || len(all) != images {
		t.Fatalf("two runs read %d and %d, %d images", first, second, len(all))
	}
	// The third image by id fails its registry each time.
	e.reg.fail["ghcr.io/example/app-3:main"] = &function.RegistryUnavailable{Reason: "status 500"}
	clear(all)
	for range 4 {
		count(e.run())
		e.ahead += followFirstPause + time.Second
	}
	if len(all) != images {
		t.Fatalf("an image that always fails kept %d others from being read", images-len(all))
	}
}

// The pause of a registry grows only while it answers nothing: one bad image must not slow down the functions of all
// other customers on it.
func TestFunctionFollowScanPauseStaysShortWhileTheRegistryAnswers(t *testing.T) {
	bad := &function.RegistryUnavailable{Reason: "status 503"}
	t.Run("a run that ends at its limit", func(t *testing.T) {
		e := newScanEnv(t)
		const images = 2*followReads + 5
		e.many(images)
		at := e.scan.hosts["ghcr.io"]
		for i := range images {
			e.reg.fail[fmt.Sprintf("ghcr.io/example/app-%d:main", i)] = bad
		}
		for i := range 3 { // down altogether: longer and longer
			if e.run(); at.failures != i+1 {
				t.Fatalf("%d failures after outage run %d", at.failures, i+1)
			}
			e.ahead += followMaxPause
		}
		clear(e.reg.fail)
		if reads := e.run(); len(reads) != followReads || at.failures != 0 {
			t.Fatalf("the registry answered %d reads and still counts %d failures", len(reads), at.failures)
		}
	})
	t.Run("a bad image behind good ones", func(t *testing.T) {
		e := newScanEnv(t)
		const images = 5
		e.many(images)
		e.reg.fail["ghcr.io/example/app-0:main"] = bad
		for i := range 5 {
			if reads := e.run(); len(reads) != images {
				t.Fatalf("run %d, a first pause after the one before, read %v", i+1, reads)
			}
			e.ahead += followFirstPause + time.Second
		}
	})
}

// An image that does not start is tried again later and later, and then no more, until the tag moves.
func TestFunctionFollowScanGivesUp(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	id := e.follows("api", repo, "main")
	e.reg.digests[repo+":main"] = scanDigest("1")
	e.cluster.refused = map[string]bool{id: true}
	for i := range followMaxFailures {
		e.run()
		if e.fn(id).DeployingID == "" || !e.settle(id, true) || e.fn(id).Image != repo+":main" || e.fn(id).LastError == "" {
			t.Fatalf("attempt %d: %+v", i+1, e.fn(id))
		}
		e.ahead = followMinInterval<<(i+1) - time.Minute
		if e.run(); e.fn(id).DeployingID != "" {
			t.Fatalf("tried again too soon after failure %d", i+1)
		}
		e.ahead = followMinInterval << (i + 1)
	}
	e.ahead = 100 * time.Hour
	if e.run(); e.fn(id).DeployingID != "" || len(e.deployments(id)) != 1+followMaxFailures {
		t.Fatal("an image that never starts is tried without end")
	}
	e.cluster.refused = nil
	e.reg.digests[repo+":main"] = scanDigest("2")
	if e.run(); e.fn(id).DeployingID == "" || !e.settle(id, false) || e.fn(id).Image != repo+"@"+scanDigest("2") {
		t.Fatal("the tag moved to an image that starts and was not deployed")
	}
}

func TestFunctionFollowScanSingleFlight(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	id := e.follows("api", repo, "main")
	e.reg.digests[repo+":main"] = scanDigest("1")
	e.reg.wait = make(chan struct{})
	done := make(chan struct{})
	go func() { e.scan.Run(e.ctx); close(done) }()
	<-e.reg.wait      // the first run is in its read
	e.scan.Run(e.ctx) // returns at once: a second read would wait here for ever
	e.reg.wait <- struct{}{}
	<-done
	if reads := e.reg.took(); len(reads) != 1 || len(e.deployments(id)) != 2 {
		t.Fatalf("read %v, %d deployments", reads, len(e.deployments(id)))
	}
}

// A location that no longer offers functions gets no rollout, whatever its tags do.
func TestFunctionFollowScanWhereFunctionsAreOff(t *testing.T) {
	e := newScanEnv(t)
	const repo = "ghcr.io/example/app"
	id := e.follows("api", repo, "main")
	e.reg.digests[repo+":main"] = scanDigest("1")
	e.provider(externalservice.StatusDisabled, fnBlock())
	if e.run(); e.fn(id).DeployingID != "" || len(e.deployments(id)) != 1 {
		t.Fatal("deployed where functions are off")
	}
}
