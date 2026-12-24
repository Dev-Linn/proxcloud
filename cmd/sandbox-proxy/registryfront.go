package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/registryfront"
	"github.com/mutex-solutions/proxcloud/pkg/certfile"
)

const (
	registryUploads     = 8    // REGISTRY_UPLOADS_PER_PROJECT when it is not set
	registryConnections = 1000 // open client connections; more of them wait
)

// registryFrontConfig reads the settings of registry-front, which the chart proxcloud-registry writes from its values:
//
//	REGISTRY_HOST                 host: the registry's name as clients write it, host[:port]. Clients are sent to
//	                              https://<host>/token, and a pass has to be made for it (Zot: http.auth.bearer.service)
//	REGISTRY_PORTAL_URL           portalURL: https://host[:port] of the portal's API as this pod reaches it. The front adds
//	                              the path of the token service
//	SSL_CERT_FILE                 portalCA: a PEM file the portal is trusted by, beside the image's own roots (Go reads it).
//	                              Unset for a portal with a publicly trusted certificate
//	REGISTRY_PUBLIC_KEY_FILE      PEM, the public half of the portal's signing key (Ed25519): the file that Zot has as
//	                              http.auth.bearer.cert. Read at the start: a changed key needs a restart
//	REGISTRY_TLS_DIR              tls.crt and tls.key, a publicly trusted certificate for host. A renewed one is read
//	                              within a minute, without a restart
//	REGISTRY_DATA_DIR             the registry's volume, Zot's storage.rootDirectory. Only read, to count what a project
//	                              has stored, so the mount can be read-only; the user must be Zot's
//	REGISTRY_UPSTREAM             Zot in this pod, http://127.0.0.1:5000. Nothing else may reach it
//	REGISTRY_UPLOADS_PER_PROJECT  how many writes of one project (opening, sending and ending an upload, a
//	                              manifest) run at a time (default 8). More of them wait
func registryFrontConfig(env func(string) string, log *slog.Logger) (registryfront.Config, error) {
	c := registryfront.Config{Host: env("REGISTRY_HOST"), PortalURL: env("REGISTRY_PORTAL_URL"), Zot: env("REGISTRY_UPSTREAM"),
		Storage: env("REGISTRY_DATA_DIR"), UploadsPerProject: registryUploads, Log: log}
	var errs []error
	for _, k := range []string{"REGISTRY_HOST", "REGISTRY_PORTAL_URL", "REGISTRY_UPSTREAM", "REGISTRY_DATA_DIR", "REGISTRY_PUBLIC_KEY_FILE", "REGISTRY_TLS_DIR"} {
		if env(k) == "" {
			errs = append(errs, fmt.Errorf("%s is required", k))
		}
	}
	if v := env("REGISTRY_UPLOADS_PER_PROJECT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			errs = append(errs, errors.New("REGISTRY_UPLOADS_PER_PROJECT must be a whole number, 1 or more"))
		}
		c.UploadsPerProject = n
	}
	if len(errs) > 0 {
		return c, errors.Join(errs...)
	}
	pem, err := os.ReadFile(env("REGISTRY_PUBLIC_KEY_FILE"))
	if err == nil {
		c.PassKey, err = registryfront.ParseKey(pem)
	}
	if err != nil {
		return c, fmt.Errorf("REGISTRY_PUBLIC_KEY_FILE: %w", err)
	}
	return c, nil
}

// registryFront runs beside Zot in the pod of the platform's container registry (internal/registryfront;
// registryFrontConfig has its settings). It serves HTTPS on :8443, and on :8081 /healthz and /readyz, which is ready once
// Zot serves too. DRAIN_TIMEOUT (default 20s) is how long open requests may finish after a SIGTERM.
func registryFront(ctx context.Context, log *slog.Logger) error {
	return serveRegistryFront(ctx, os.Getenv, log, ":8443", ":8081")
}

func serveRegistryFront(ctx context.Context, env func(string) string, log *slog.Logger, addr, healthAddr string) error {
	c, err := registryFrontConfig(env, log)
	if err != nil {
		return err
	}
	front, err := registryfront.New(c)
	if err != nil {
		return err
	}
	dir := env("REGISTRY_TLS_DIR")
	cert, err := certfile.Files(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		return fmt.Errorf("REGISTRY_TLS_DIR: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		rctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := front.Ready(rctx); err != nil {
			http.Error(w, "waiting for Zot", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	health := &http.Server{Addr: healthAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer func() { _ = health.Close() }()
	// HTTP/1.1 only: a connection carries one request at a time, so the limit on connections is one on requests.
	var h1 http.Protocols
	h1.SetHTTP1(true)
	var inflight atomic.Int64
	// No ReadTimeout and no WriteTimeout: a layer takes as long as its line needs. The front ends the ones that stall.
	proxy := &http.Server{Addr: addr, Handler: counted(front, &inflight), Protocols: &h1, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: cert},
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug)} // else a line for each scanner's handshake

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	for s, limit := range map[*http.Server]int{health: 0, proxy: registryConnections} {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return err
		}
		go func() {
			if err := serveOn(s, ln, limit); !errors.Is(err, http.ErrServerClosed) {
				stop(err)
			}
		}()
	}
	go front.Run(ctx)
	log.Info("registry-front started", "host", c.Host, "portal", c.PortalURL, "uploadsPerProject", c.UploadsPerProject)
	<-ctx.Done()
	wait := drainFor(env)
	log.Info("registry-front stopping: open requests may finish", "drain", wait.String())
	sctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	stopServing(sctx, proxy, &inflight)
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
