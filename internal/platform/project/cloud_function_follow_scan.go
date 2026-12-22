package project

// cloud_function_follow_scan.go is the job behind image.follow: every 30 s it reads the tags that functions follow and
// starts a rollout of each function whose tag moved. Nothing can opt a function in yet, so today a run is one query.

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

const (
	// followPage and followReads bound what one run does per registry: the functions it looks at, and the images it
	// reads. What it does not get to is first in the next run.
	followPage  = 100
	followReads = 20
	// followHostTime is how long a run works on one registry before it stops taking up more. A rollout that has
	// begun is not cut by it.
	followHostTime = 20 * time.Second
	// followMinInterval is the least time between a function's newest deployment, whoever made it, and one of the
	// job: a tag that moves all the time costs a rollout every five minutes, not every run.
	followMinInterval = 5 * time.Minute
	// followMaxFailures is how often in a row one image is tried. The wait doubles with each failure (10, 20, 40
	// minutes); then the image is left alone until the tag moves or the function is deployed otherwise. Without an
	// end the failures would push every deployment there is to roll back to out of the history (keepDeployments).
	followMaxFailures = 4
	// A registry that answers 429 or 5xx, or not at all, is left alone for a minute, doubling up to followMaxPause
	// until it answers a read again, and for as long as it asks to be.
	followFirstPause = time.Minute
	followMaxPause   = 30 * time.Minute
)

// FunctionFollowScan is the scheduled scan of followed tags. Its state is kept in memory.
//
// ponytail: each API replica has its own state, so another replica may ask a paused registry once more, and a restart
// forgets the pauses. Store it beside the reaper's record if a registry ever minds.
type FunctionFollowScan struct {
	h        *Handler
	resolver function.DigestResolver
	running  sync.Mutex
	hosts    map[string]*followHost
}

// followHost is where the scan is with one registry.
type followHost struct {
	after    string    // the last function looked at: the next run goes on behind it ("" = from the start)
	until    time.Time // the registry is not asked before
	failures int       // runs in a row that ended at an unavailable registry with no read answered
}

func (h *Handler) NewFunctionFollowScan(resolver function.DigestResolver) *FunctionFollowScan {
	s := &FunctionFollowScan{h: h, resolver: resolver, hosts: map[string]*followHost{}}
	for _, host := range function.FollowRegistries {
		s.hosts[host] = &followHost{}
	}
	return s
}

// followedFunctions selects the functions whose tag may be read. tagFollowTarget decides again on each record.
func followedFunctions() pgdoc.M {
	return pgdoc.M{
		"imageFollow.revision": pgdoc.M{"$exists": true}, "imageFollow.paused": pgdoc.M{"$ne": true},
		"registryAuth": nil, "deployingId": nil, "suspended": pgdoc.M{"$ne": true},
	}
}

// Run is one pass. A run that finds another in progress does nothing (the scheduler's lock keeps the replicas apart).
func (s *FunctionFollowScan) Run(ctx context.Context) {
	if s.h.fns == nil || s.h.functionFor == nil || !s.running.TryLock() {
		return
	}
	defer s.running.Unlock()
	if found, err := s.h.fns.Exists(ctx, followedFunctions()); err != nil || !found {
		if err != nil {
			slog.Warn("function follow: look for followed tags", "err", err)
		}
		return
	}
	for _, host := range function.FollowRegistries {
		if ctx.Err() == nil {
			s.scan(ctx, host, s.hosts[host])
		}
	}
}

// scan is a run's work on the functions of one registry, by id from where the last run stopped. Ids are random, so
// the functions of one project do not stand together in front of the others.
func (s *FunctionFollowScan) scan(ctx context.Context, host string, at *followHost) {
	if s.h.fnNow().Before(at.until) {
		return
	}
	filter := followedFunctions()
	filter["image"] = pgdoc.M{"$regex": "^" + regexp.QuoteMeta(host) + "/"}
	filter["_id"] = pgdoc.M{"$gt": at.after}
	var fns []functionDoc
	if err := s.h.fns.Find(ctx, filter, &fns, pgdoc.Sort(pgdoc.Asc("_id")), pgdoc.Limit(followPage)); err != nil {
		slog.Warn("function follow: list functions", "registry", host, "err", err)
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, followHostTime)
	defer cancel()
	last := len(fns) < followPage // nothing stands behind this page: the next run begins at the start
	reads := &followRun{resolver: s.resolver, seen: map[string]followRead{}}
	for i := range fns {
		fn := &fns[i]
		if readCtx.Err() != nil {
			return
		}
		err := s.follow(ctx, readCtx, fn, function.TagSync{Resolver: reads})
		if reads.answered { // here and not behind the loop: a run also ends in the middle of it
			at.failures = 0
		}
		var down *function.RegistryUnavailable
		switch {
		case errors.Is(err, errFollowRunFull) || (err != nil && readCtx.Err() != nil):
			return // not looked at: the next run begins with this one
		case errors.As(err, &down):
			at.after = fn.ID // not this one first again: its image may be all that the registry fails on
			if last && i == len(fns)-1 {
				at.after = ""
			}
			at.failures++
			pause := max(down.RetryAfter, min(followFirstPause<<min(at.failures-1, 10), followMaxPause))
			at.until = s.h.fnNow().Add(pause)
			slog.Warn("function follow: registry left alone for a while", "registry", host, "for", pause, "err", err)
			return
		case err != nil: // this function's own: a tag that is gone or private, an image that cannot be followed
			slog.Debug("function follow: tag not followed", "function", fn.ID, "err", err)
		}
		at.after = fn.ID
	}
	if last {
		at.after = ""
	}
}

// follow looks at one function: it reads its tag when a rollout may start at all, and starts it when the tag moved.
// It returns the error of the read; a rollout that is refused is logged, and the next run plans it anew.
func (s *FunctionFollowScan) follow(ctx, readCtx context.Context, fn *functionDoc, tags function.TagSync) error {
	h := s.h
	var deps []functionDeployment // newest first
	if err := h.fnDeps.Find(ctx, pgdoc.M{"functionId": fn.ID}, &deps, pgdoc.Sort(pgdoc.DescK("seq", pgdoc.KNum))); err != nil {
		slog.Warn("function follow: list deployments", "function", fn.ID, "err", err)
		return nil
	}
	var serving *functionDeployment
	for i := range deps {
		if deps[i].ID == fn.CurrentDeploymentID {
			serving = &deps[i]
		}
	}
	target, ok := fn.tagFollowTarget(serving)
	if !ok || !followDue(deps, "", h.fnNow()) {
		return nil
	}
	proposal, err := tags.PlanFollowRollout(readCtx, target)
	if err != nil {
		return err
	}
	next, ok := proposal.Apply(target)
	if !ok || !followDue(deps, next.Image, h.fnNow()) {
		return nil
	}
	err = h.startFollowDeployment(ctx, *fn, *serving, proposal)
	var unbillable sandboxForbidden
	switch {
	case err == nil:
		slog.Info("function follow: the tag moved, rolling out", "function", fn.ID, "project", fn.ProjectID, "image", next.Image)
	case errors.Is(err, errFollowStale), errors.Is(err, errFunctionBusy), errors.Is(err, function.ErrDisabled), errors.As(err, &unbillable):
		slog.Debug("function follow: no rollout now", "function", fn.ID, "err", err)
	default:
		slog.Warn("function follow: rollout not started", "function", fn.ID, "project", fn.ProjectID, "err", err)
	}
	return nil
}

// followDue reports whether the job may deploy image now, by the function's deployments (newest first): not within
// followMinInterval of the newest one, longer after each failure of the same image in a row, and not at all after
// followMaxFailures of them. "" is any image: whether it is worth reading the tag.
func followDue(deps []functionDeployment, image string, now time.Time) bool {
	failed := 0
	for failed < len(deps) && deps[failed].State == depFailed && deps[failed].Image == image {
		failed++
	}
	return failed < followMaxFailures &&
		(len(deps) == 0 || deps[0].CreatedAt == nil || !now.Before(deps[0].CreatedAt.Add(followMinInterval<<failed)))
}

// errFollowRunFull ends a run at followReads images.
var errFollowRunFull = errors.New("the run has read as many tags as it may")

// followRun reads each image once per run, however many functions follow it. Nothing is kept for the next run.
type followRun struct {
	resolver function.DigestResolver
	seen     map[string]followRead
	answered bool // the registry answered a read; that a tag is gone or private is an answer too
}

type followRead struct {
	digest string
	err    error
}

func (r *followRun) Resolve(ctx context.Context, repository, tag string) (string, error) {
	key := repository + ":" + tag
	read, ok := r.seen[key]
	if !ok {
		if len(r.seen) >= followReads {
			return "", errFollowRunFull
		}
		read.digest, read.err = r.resolver.Resolve(ctx, repository, tag)
		r.seen[key] = read
		var down *function.RegistryUnavailable
		r.answered = r.answered || !errors.As(read.err, &down)
	}
	return read.digest, read.err
}
