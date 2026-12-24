// Command sandbox-proxy routes https://<port>-<sandboxID>.<domain> to the sandbox pod (docs/managed-sandbox.md §4).
// TLS ends here: the wildcard certificate is a mounted Secret, read again when it is renewed. The public entry in
// front only passes TCP through.
//
// With FUNCTION_DOMAIN set it also routes https://<name>-<6 hex>.<FUNCTION_DOMAIN> to the instances of a serverless
// function, wakes a function that has none and tells the portal which functions have traffic. Every other host
// takes the sandbox path as before. FUNCTION_INTERNAL_SOURCES keeps function hosts to callers from a list of address
// ranges.
//
// With FUNCTION_PUBLIC_DOMAIN set it is the public proxy instead, a second Deployment that faces the internet: it
// routes https://<name>-<6 hex>.<FUNCTION_PUBLIC_DOMAIN> for the functions with the public mark only, and serves no
// sandbox (publicMode).
//
//	sandbox-proxy [serve]     serve (in the sandbox cluster)
//	sandbox-proxy cert-sync   copy the wildcard certificate from the services cluster to the sandbox cluster
//	sandbox-proxy registry-users  keep the sandbox registry's accounts in step with the sandbox cluster's projects
//	sandbox-proxy registry-front  stand in front of the platform's container registry: logins, quotas
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/netutil"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/sandboxproxy"
	"github.com/mutex-solutions/proxcloud/pkg/certfile"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	run := serve
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
		case "cert-sync":
			run = certSync
		case "registry-users":
			run = registryUsers
		case "registry-front":
			run = registryFront
		default:
			// An image older than the subcommand would otherwise serve, and its pod would wait for a readiness that
			// never comes with no cause in the log.
			log.Error("sandbox-proxy: unknown subcommand", "arg", os.Args[1])
			os.Exit(2)
		}
	}
	if err := run(ctx, log); err != nil {
		log.Error("sandbox-proxy", "err", err)
		os.Exit(1)
	}
}

// handler is what serve listens with: the sandbox handler, and in front of it the function handler when
// FUNCTION_DOMAIN is set. Function mode needs PROXCLOUD_FUNCTION_WAKE_URL (the portal's function routes,
// .../internal/functions) and PROXCLOUD_FUNCTION_WAKE_TOKEN, a token of its own: the sandbox wake token is not
// taken for it. Without them no function could start and all would be reaped as idle, so the mode stays off and the
// log says so; the proxy does not exit, because sandboxes are served by the same process. So does a
// FUNCTION_INTERNAL_SOURCES that does not parse: the list is there to close function hosts to everyone else, and
// serving everyone would open them. drain ends the activity
// reports with a last one; it is called once the listener has shut down.
func handler(env func(string) string, k cluster, log *slog.Logger) (h http.Handler, drain func(), functions bool) {
	cache := sandboxproxy.NewCache(sandboxproxy.K8sLookup(k), 2*time.Second, 2*time.Second) // short hits: a killed sandbox's IP may be reused by another pod
	waker := sandboxproxy.NewWaker(env("PROXCLOUD_WAKE_URL"), env("PROXCLOUD_WAKE_TOKEN"))
	h = sandboxproxy.WakingHandler(env("SANDBOX_DOMAIN"), cache.Lookup, waker, cache.Forget, log)
	fnDomain := strings.ToLower(env("FUNCTION_DOMAIN"))
	if fnDomain == "" {
		return h, func() {}, false
	}
	fnWaker := sandboxproxy.NewWaker(env("PROXCLOUD_FUNCTION_WAKE_URL"), env("PROXCLOUD_FUNCTION_WAKE_TOKEN"))
	if fnWaker == nil {
		log.Error("FUNCTION_DOMAIN is set without PROXCLOUD_FUNCTION_WAKE_URL and PROXCLOUD_FUNCTION_WAKE_TOKEN: functions are not served")
		return h, func() {}, false
	}
	sources, err := internalSources(env("FUNCTION_INTERNAL_SOURCES"))
	if err != nil {
		// Serving every caller would open what the list was set to close.
		log.Error("FUNCTION_INTERNAL_SOURCES does not parse: functions are not served", "err", err)
		return h, func() {}, false
	}
	act, drain := reporting(fnWaker, log)
	fn := sandboxproxy.FunctionHandler(fnDomain, sandboxproxy.K8sFnLookup(k), sandboxproxy.K8sFnPods(k), fnWaker, act, log)
	if len(sources) > 0 {
		log.Info("function hosts are served only to the internal sources", "sources", fmt.Sprint(sources))
	}
	return sandboxproxy.WithFunctions(fnDomain, sandboxproxy.InternalSources(sources, fn), h), drain, true
}

// reporting starts the activity reports of a proxy in function mode. They outlive the listener: they go on while the
// requests drain, and drain ends them with a last one.
func reporting(w *sandboxproxy.Waker, log *slog.Logger) (*sandboxproxy.Activity, func()) {
	act := sandboxproxy.NewActivity()
	actx, cancel := context.WithCancel(context.Background())
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		act.Run(actx, w, sandboxproxy.FnActivityEvery, log)
	}()
	return act, func() {
		cancel()
		<-reported // never two reports at once: the last one must be the last to arrive
		act.Stop(context.Background(), w, log)
	}
}

// privateSettings are the private proxy's: the public one is never started with any of them. With a sandbox or
// function domain it would serve what only the private address may reach; with the private proxy's or the sandbox
// wake token, a broken public pod could wake and keep awake every function and sandbox.
var privateSettings = []string{"SANDBOX_DOMAIN", "FUNCTION_DOMAIN", "FUNCTION_INTERNAL_SOURCES", "PROXCLOUD_WAKE_URL",
	"PROXCLOUD_WAKE_TOKEN", "PROXCLOUD_FUNCTION_WAKE_TOKEN"}

// publicMode reads the public proxy's settings: no domain and nil without FUNCTION_PUBLIC_DOMAIN, which selects the
// mode and carries the public zone. The public proxy faces the internet, so a setting that would make it anything else,
// or leave it without what it needs, is an error and the process exits. That is the opposite of function mode, which
// stays off and lets the proxy serve sandboxes. It needs SANDBOX_TLS_DIR (its certificate, read now),
// PROXCLOUD_FUNCTION_WAKE_URL (the portal's function routes) and PROXCLOUD_FUNCTION_PUBLIC_WAKE_TOKEN (a bearer of its
// own, which the portal takes for functions with the mark only). It takes FUNCTION_PUBLIC_RATE_LIMIT ("<rps>/<burst>",
// the provider's limit, default 20/40), FUNCTION_PUBLIC_REPLICAS (its replica count, default 1),
// FUNCTION_PUBLIC_MAX_BODY_BYTES (default 32 MiB) and FUNCTION_PUBLIC_MAX_CONNECTIONS (per replica, default 1000).
func publicMode(env func(string) string) (string, *sandboxproxy.FnPublic, error) {
	domain := strings.TrimSuffix(strings.ToLower(env("FUNCTION_PUBLIC_DOMAIN")), ".")
	if domain == "" {
		return "", nil, nil
	}
	var errs []error
	for _, k := range privateSettings {
		if env(k) != "" {
			errs = append(errs, fmt.Errorf("%s is a setting of the private proxy", k))
		}
	}
	for _, k := range []string{"SANDBOX_TLS_DIR", "PROXCLOUD_FUNCTION_WAKE_URL", "PROXCLOUD_FUNCTION_PUBLIC_WAKE_TOKEN"} {
		if env(k) == "" {
			errs = append(errs, fmt.Errorf("%s is required", k))
		}
	}
	// Never plain HTTP, and never a wait for a certificate: the platform stores it before it switches the mode on.
	if dir := env("SANDBOX_TLS_DIR"); dir != "" {
		if _, err := certfile.Files(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")); err != nil {
			errs = append(errs, fmt.Errorf("no certificate in SANDBOX_TLS_DIR: %w", err))
		}
	}
	pub := sandboxproxy.NewFnPublic()
	if v := env("FUNCTION_PUBLIC_RATE_LIMIT"); v != "" {
		var ok bool
		if pub.RateLimit, ok = sandboxproxy.ParseRateLimit(v); !ok {
			errs = append(errs, errors.New("FUNCTION_PUBLIC_RATE_LIMIT must be <rps>/<burst>, each 1 or more"))
		}
	}
	count := func(k string, n int) int {
		if v := env(k); v != "" {
			if c, err := strconv.Atoi(v); err != nil || c < 1 {
				errs = append(errs, fmt.Errorf("%s must be a whole number, 1 or more", k))
			} else {
				n = c
			}
		}
		return n
	}
	pub.Replicas = count("FUNCTION_PUBLIC_REPLICAS", pub.Replicas)
	pub.MaxBodyBytes = int64(count("FUNCTION_PUBLIC_MAX_BODY_BYTES", int(pub.MaxBodyBytes)))
	pub.MaxConnections = count("FUNCTION_PUBLIC_MAX_CONNECTIONS", pub.MaxConnections)
	if err := errors.Join(errs...); err != nil {
		return "", nil, fmt.Errorf("FUNCTION_PUBLIC_DOMAIN: %w", err)
	}
	return domain, pub, nil
}

// publicHandler is what the public proxy serves with: the function hosts under its zone of the functions with the
// mark, and the 404 of an unknown host for every other request. It reports to the portal's function routes with its
// own bearer; drain ends the reports.
func publicHandler(domain string, pub *sandboxproxy.FnPublic, env func(string) string, k sandboxproxy.FnLister, log *slog.Logger) (http.Handler, func()) {
	waker := sandboxproxy.NewWaker(env("PROXCLOUD_FUNCTION_WAKE_URL"), env("PROXCLOUD_FUNCTION_PUBLIC_WAKE_TOKEN"))
	act, drain := reporting(waker, log)
	return sandboxproxy.PublicFunctionHandler(domain, pub, sandboxproxy.K8sFnPublicLookup(k), sandboxproxy.K8sFnPods(k), waker, act, log), drain
}

// serveOn serves s on ln, at most limit connections at once (0: no cap). A connection above the cap is not accepted
// until one ends: it waits in the kernel's queue and holds nothing of this process.
func serveOn(s *http.Server, ln net.Listener, limit int) error {
	if limit > 0 {
		ln = netutil.LimitListener(ln, limit)
	}
	if s.TLSConfig != nil {
		return s.ServeTLS(ln, "", "")
	}
	return s.Serve(ln)
}

// internalSources reads FUNCTION_INTERNAL_SOURCES: address ranges in CIDR form, separated by commas. Empty: no list,
// every caller is served.
func internalSources(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// cluster is what serve reads of the cluster: sandbox pods, and in function mode the function Deployments and
// their pods.
type cluster interface {
	sandboxproxy.PodLister
	sandboxproxy.FnLister
}

// serve: SANDBOX_DOMAIN (required); SANDBOX_TLS_DIR with tls.crt and tls.key (HTTPS on :8443; unset = plain HTTP on
// :8080, for tests only); PROXCLOUD_WAKE_URL and PROXCLOUD_WAKE_TOKEN for E2B autoResume (unset = off); FUNCTION_DOMAIN
// with PROXCLOUD_FUNCTION_WAKE_URL and PROXCLOUD_FUNCTION_WAKE_TOKEN for functions (unset = off), and
// FUNCTION_INTERNAL_SOURCES to serve function hosts only to callers from those CIDR ranges (unset = every caller; a
// value that does not parse turns functions off). Health on :8081. FUNCTION_PUBLIC_DOMAIN makes it the public proxy
// (publicMode).
func serve(ctx context.Context, log *slog.Logger) error {
	publicDomain, pub, err := publicMode(os.Getenv)
	if err != nil {
		return err
	}
	domain := cmp.Or(publicDomain, os.Getenv("SANDBOX_DOMAIN"))
	if domain == "" {
		return errors.New("SANDBOX_DOMAIN is required")
	}
	k, err := kamajik8s.NewInCluster()
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	listen := func(s *http.Server, limit int) {
		ln, err := net.Listen("tcp", s.Addr)
		if err == nil {
			err = serveOn(s, ln, limit)
		}
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("listen", "addr", s.Addr, "err", err)
			stop()
		}
	}
	// Health first: alive while the proxy waits for its certificate, ready once it serves.
	var ready atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "waiting for the certificate", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	health := &http.Server{Addr: ":8081", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go listen(health, 0)

	// No WriteTimeout/ReadTimeout: sandbox responses and WebSockets stream indefinitely.
	proxy := &http.Server{Addr: ":8080", ReadHeaderTimeout: 10 * time.Second}
	maxConns := 0
	if pub != nil { // anyone can open a connection: one that sends nothing more is not kept, and they are counted
		proxy.IdleTimeout, maxConns = 2*time.Minute, pub.MaxConnections
	}
	if dir := os.Getenv("SANDBOX_TLS_DIR"); dir != "" {
		// The Secret is empty until cert-sync's first copy: wait for it rather than crash-loop into a long backoff.
		var get func(*tls.ClientHelloInfo) (*tls.Certificate, error)
		for get == nil && ctx.Err() == nil {
			if get, err = certfile.Files(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")); err != nil {
				if pub != nil { // read at start (publicMode), gone since
					return fmt.Errorf("the public proxy has no certificate in %s: %w", dir, err)
				}
				log.Warn("waiting for the certificate", "dir", dir, "err", err)
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Second):
				}
			}
		}
		proxy.Addr = ":8443"
		proxy.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: get}
	}
	drain := func() {}
	var inflight atomic.Int64
	if ctx.Err() == nil {
		// Built only now: in function mode it starts the activity reports, which tell the portal this replica serves.
		var functions bool
		var h http.Handler
		if pub != nil {
			h, drain = publicHandler(domain, pub, os.Getenv, k, log)
			functions = true
		} else {
			h, drain, functions = handler(os.Getenv, k, log)
		}
		proxy.Handler = counted(h, &inflight)
		go listen(proxy, maxConns)
		ready.Store(true)
		log.Info("sandbox-proxy started", "domain", domain, "addr", proxy.Addr, "tls", proxy.TLSConfig != nil,
			"wake", os.Getenv("PROXCLOUD_WAKE_URL") != "" && os.Getenv("PROXCLOUD_WAKE_TOKEN") != "", "functions", functions,
			"public", pub != nil)
	}
	<-ctx.Done()
	wait := drainFor(os.Getenv)
	log.Info("sandbox-proxy stopping: open requests may finish", "drain", wait.String())
	sctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	stopServing(sctx, proxy, &inflight)
	drain()
	_ = health.Shutdown(sctx)
	return nil
}

// drainFor is how long a stopping proxy lets its open requests finish: DRAIN_TIMEOUT (a Go duration), else 20 s. The
// chart sets it below the pod's grace period, which must also cover the preStop wait before the SIGTERM; a request
// still open at the end is cut.
func drainFor(env func(string) string) time.Duration {
	if d, err := time.ParseDuration(env("DRAIN_TIMEOUT")); err == nil && d > 0 {
		return d
	}
	return 20 * time.Second
}

// counted keeps n at the number of requests h is serving, an upgraded one (a WebSocket) for as long as it is open.
func counted(h http.Handler, n *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		defer n.Add(-1)
		h.ServeHTTP(w, r)
	})
}

// stopServing closes s's listener and waits until no request is open or ctx ends. Shutdown alone waits for neither
// a hijacked connection nor the handler that copies it, so every WebSocket would end at once.
func stopServing(ctx context.Context, s *http.Server, inflight *atomic.Int64) {
	_ = s.Shutdown(ctx)
	for inflight.Load() > 0 && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// certSync runs on the services cluster: CERT_SOURCE (namespace/name, read with the pod's service account),
// CERT_TARGET (namespace/name on the sandbox cluster), TARGET_KUBECONFIG (a credential that may get and patch that
// one Secret) and SANDBOX_DOMAIN (a certificate that does not cover *.<domain> is not copied). It copies every
// SYNC_INTERVAL (default 1m).
func certSync(ctx context.Context, log *slog.Logger) error {
	from, err1 := ref(os.Getenv("CERT_SOURCE"))
	to, err2 := ref(os.Getenv("CERT_TARGET"))
	domain := os.Getenv("SANDBOX_DOMAIN")
	if domain == "" {
		err2 = errors.Join(err2, errors.New("SANDBOX_DOMAIN is required"))
	}
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	src, err := kamajik8s.NewInCluster()
	if err != nil {
		return err
	}
	kc, err := os.ReadFile(os.Getenv("TARGET_KUBECONFIG"))
	if err != nil {
		return err
	}
	dst, err := kamajik8s.New(string(kc))
	if err != nil {
		return err
	}
	every := time.Minute
	if d, err := time.ParseDuration(os.Getenv("SYNC_INTERVAL")); err == nil && d > 0 {
		every = d
	}
	log.Info("cert-sync started", "from", from, "to", to, "every", every.String())
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		switch changed, err := sandboxproxy.SyncCert(ctx, src, from, dst, to, domain); {
		case err != nil:
			log.Error("cert-sync", "err", err)
		case changed:
			log.Info("cert-sync: certificate copied", "to", to)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// registryUsers runs next to the sandbox registry (Zot) on the services cluster (docs/managed-sandbox.md §6):
// ZOT_BASE (Zot's config without auth and access rules), ZOT_DIR (where it writes config.json and htpasswd for Zot),
// REGISTRY_HOST (the registry as the nodes pull from it), REGISTRY_USERS_DIR (files admin, push, pull-nodes and key),
// TARGET_KUBECONFIG (the sandbox cluster: list namespaces, read and write the pull Secrets), SYSTEM_NAMESPACE (default
// sandbox-system), SERVICE_ID (optional: only that sandbox provider's projects) and SYNC_INTERVAL (default 30s). Ready on :8081 once Zot's files are written, so a native sidecar
// holds Zot back until then.
func registryUsers(ctx context.Context, log *slog.Logger) error {
	base := map[string]any{}
	b, err := os.ReadFile(os.Getenv("ZOT_BASE"))
	if err == nil {
		err = json.Unmarshal(b, &base)
	}
	if err != nil {
		return fmt.Errorf("ZOT_BASE: %w", err)
	}
	static, key, err := sandboxproxy.ReadRegistryUsersDir(os.Getenv("REGISTRY_USERS_DIR"))
	if err != nil {
		return fmt.Errorf("REGISTRY_USERS_DIR: %w", err)
	}
	host, dir := os.Getenv("REGISTRY_HOST"), os.Getenv("ZOT_DIR")
	if host == "" || dir == "" {
		return errors.New("REGISTRY_HOST and ZOT_DIR are required")
	}
	kc, err := os.ReadFile(os.Getenv("TARGET_KUBECONFIG"))
	if err != nil {
		return err
	}
	dst, err := kamajik8s.New(string(kc))
	if err != nil {
		return err
	}
	sysNS := os.Getenv("SYSTEM_NAMESPACE")
	if sysNS == "" {
		sysNS = "sandbox-system"
	}
	every := 30 * time.Second
	if d, err := time.ParseDuration(os.Getenv("SYNC_INTERVAL")); err == nil && d > 0 {
		every = d
	}
	u := &sandboxproxy.RegistryUsers{Base: base, Host: host, Key: key, Static: static, Dir: dir, SystemNS: sysNS,
		ServiceID: os.Getenv("SERVICE_ID"), API: dst}
	var ready atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "registry config not written yet", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	health := &http.Server{Addr: ":8081", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := health.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Error("listen", "addr", health.Addr, "err", err)
		}
	}()
	defer func() { _ = health.Close() }()
	log.Info("registry-users started", "host", host, "every", every.String())
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		changed, err := u.Pass(ctx)
		if changed {
			log.Info("registry-users: registry config written")
		}
		ready.Store(u.Ready())
		if err != nil {
			log.Error("registry-users", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func ref(s string) (sandboxproxy.SecretRef, error) {
	ns, name, ok := strings.Cut(s, "/")
	if !ok || ns == "" || name == "" {
		return sandboxproxy.SecretRef{}, errors.New("want namespace/name, got " + s)
	}
	return sandboxproxy.SecretRef{Namespace: ns, Name: name}, nil
}
