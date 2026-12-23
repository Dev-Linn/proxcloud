// The shared update service (README.md): it tells an app its newest version and counts installations.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/time/rate"
)

// version is set by the image build.
var version = "dev"

// channel names one channel of one app.
type channel struct{ app, name string }

type service struct {
	*settings
	db                  *sql.DB
	now                 func() time.Time // the tests set it, and the two addresses
	posthogURL, keysURL string
	client              *http.Client

	mu        sync.RWMutex
	published map[channel]release // as in the database, so that latest needs none

	publishing sync.Mutex
	keys       githubKeys
	posthog    backoff
	metrics    metrics
	complain   rate.Sometimes
}

func newService(set *settings, db *sql.DB, now func() time.Time) *service {
	return &service{settings: set, db: db, now: now, posthogURL: posthogURL, keysURL: issuer + "/.well-known/jwks",
		published: map[channel]release{}, metrics: newMetrics(now()), complain: rate.Sometimes{Interval: time.Minute},
		client: &http.Client{Timeout: 30 * time.Second,
			// A redirect would take the data and the key to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// run serves until ctx ends, then finishes the requests it has.
func (s *service) run(ctx context.Context, public, internal net.Listener) error {
	if err := s.prepare(ctx); err != nil {
		return err
	}
	// net/http would write the address of a client with its errors.
	quiet := log.New(io.Discard, "", 0)
	front := &http.Server{Handler: s, MaxHeaderBytes: 8 << 10, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: quiet}
	back := &http.Server{Handler: s.internal(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, ErrorLog: quiet}

	tasks, stop := context.WithCancel(context.Background())
	var working sync.WaitGroup
	working.Go(func() { repeat(tasks, time.Hour, s.hourly) })
	working.Go(func() { repeat(tasks, 5*time.Minute, s.sendEvents) })
	failed := make(chan error, 2)
	go func() { failed <- front.Serve(public) }()
	go func() { failed <- back.Serve(internal) }()

	var err error
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	last, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = errors.Join(err, front.Shutdown(last))
	stop()
	working.Wait()
	back.Close()
	return err
}

func repeat(ctx context.Context, pause time.Duration, do func(context.Context)) {
	for {
		do(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

func start() error {
	path := flag.String("db", "/data/app-updates.db", "the database")
	config := flag.String("config", "/etc/app-updates/apps.yaml", "the apps")
	flag.Parse()
	file, err := os.ReadFile(*config)
	if err != nil {
		return err
	}
	set, err := load(file, os.Getenv)
	if err != nil {
		return err
	}
	db, err := openStore(*path, os.Getenv("FIRST_START"), time.Now())
	if err != nil {
		return err
	}
	defer db.Close()
	public, err := net.Listen("tcp", ":8080")
	if err != nil {
		return err
	}
	internal, err := net.Listen("tcp", ":9090")
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	log.Printf("app-updates %s starts: %s", version, strings.Join(slices.Sorted(maps.Keys(set.apps)), ", "))
	if err := newService(set, db, time.Now).run(ctx, public, internal); err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	log.Print("stopped")
	return nil
}

func main() {
	if err := start(); err != nil {
		log.Fatal(err)
	}
}
