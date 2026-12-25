package admin

// platform_cert.go — the operator's own certificates of an installation (internal/platformlife/certificate.go):
//
//	PUT /admin/platform/installations/{id}/certificates/{use}  {certificate, privateKey}: PEM chain and PEM key,
//	                                                           checked and stored sealed in place of the one stored
//	                                                           for use (service:manage)
//
// use is "sandbox" (sandbox-proxy's wildcard for *.<spec.sandbox.domain>, served once spec.sandbox.tls.mode is secret
// and a run wrote it), "s3-gateway" (the services gateway's certificate for spec.objectStore.host, served once
// spec.objectStore.tls.mode is upload and a run wrote it) or "registry" (the registry's for spec.registry.host, the same
// way; only a publicly trusted one). A refused upload is a 400 invalid_certificate and changes
// nothing. The answer is the installation, whose certificates list what each stored certificate says; no answer, log
// line or audit entry holds the key (the audit entry holds the fingerprints).
//
// PUT …/store-acme-token {provider:"cloudflare", token, use?} stores the gateway's ACME DNS-01 solver token sealed in place
// of the one stored, or with use "registry" the registry's own (write-only: no route returns it, only whether one is stored). The audit entry records the
// provider and whether it replaced one, never the token.
//
// GET …/object-store-ca answers the internal CA certificate (public PEM) recorded by the last run for the portal's
// admin path trust and the admin UI's "Download CA"; never the key. It is a JSON answer {ca, sum} so the admin UI
// downloads it through the same authenticated client as every other admin read.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func (h *Handler) platformCertificate(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	var req struct {
		Certificate string `json:"certificate"`
		PrivateKey  string `json:"privateKey"`
	}
	// A body that is not JSON may hold a key: its decode error is not passed on.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*pve.LBMaxCertBundle)).Decode(&req); err != nil {
		platformErr(w, http.StatusBadRequest, "invalid_certificate", "Send the certificate chain and the private key as JSON text fields certificate and privateKey", nil)
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	use := chi.URLParam(r, "use")
	if use != platformlife.CertSandbox && use != platformlife.CertStore && use != platformlife.CertRegistry {
		platformErr(w, http.StatusNotFound, "not_found", "An installation stores a certificate for use "+platformlife.CertSandbox+", "+platformlife.CertStore+" or "+platformlife.CertRegistry+" only", nil)
		return
	}
	domain, ok := in.CertificateDomain(use)
	if !ok {
		if use == platformlife.CertStore {
			platformErr(w, http.StatusConflict, "no_store_host", "Save the object store settings with an enabled gateway first: the certificate is checked against its s3.<site> host", nil)
			return
		}
		if use == platformlife.CertRegistry {
			platformErr(w, http.StatusConflict, "no_registry_host", "Save spec.registry with its host first, a DNS name in lower case: the certificate is checked against it. With enabled false the save needs no certificate yet", nil)
			return
		}
		platformErr(w, http.StatusConflict, "no_sandbox_domain", "Save the sandbox settings with a placement and a domain first: the certificate is checked against *.<domain>", nil)
		return
	}
	before := map[string]any{}
	if sec, err := h.platform.Secrets(r.Context(), in.ID); httpx.WriteError(w, err) {
		return
	} else if old := sec.CertificateOf(use); old != nil {
		before["fingerprint"] = old.Fingerprint
	}
	c, err := h.platform.SaveCertificate(r.Context(), in.ID, use, domain, req.Certificate, req.PrivateKey, adminActor(r))
	var refused *platformlife.CertificateRefused
	switch {
	case errors.As(err, &refused):
		platformErr(w, http.StatusBadRequest, "invalid_certificate", refused.Reason, nil)
		return
	case errors.Is(err, platformlife.ErrNoCertificateKey):
		platformErr(w, http.StatusConflict, "no_encryption_key", err.Error(), nil)
		return
	case httpx.WriteError(w, err):
		return
	}
	audit.RecordSnapshots(r.Context(), map[string]any{"certificates": map[string]any{use: before}},
		map[string]any{"certificates": map[string]any{use: map[string]any{"fingerprint": c.Fingerprint}}})
	v, err := h.platformView(r, in)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

// platformStoreACMEToken is PUT …/store-acme-token: the Cloudflare API token of the gateway's ACME DNS-01 solver,
// write-only and sealed (Store.SaveStoreACMEToken). 400 for an empty or short token, 404 for an unknown provider,
// 409 no_encryption_key without a data key.
func (h *Handler) platformStoreACMEToken(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, externalServiceManagePerm) {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Token    string `json:"token"`
		Use      string `json:"use"`
	}
	// A body that is not JSON may hold the token: its decode error is not passed on.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		platformErr(w, http.StatusBadRequest, "invalid_token", "Send the ACME DNS provider and token as JSON text fields provider and token", nil)
		return
	}
	if req.Provider != "cloudflare" {
		platformErr(w, http.StatusNotFound, "not_found", "Only the cloudflare ACME DNS provider is supported", nil)
		return
	}
	if req.Use != "" && req.Use != platformlife.CertStore && req.Use != platformlife.CertRegistry {
		platformErr(w, http.StatusNotFound, "not_found", "A token is stored for use "+platformlife.CertStore+" or "+platformlife.CertRegistry+" only", nil)
		return
	}
	token := strings.TrimSpace(req.Token)
	if len(token) < platformlife.MinCloudflareToken || strings.ContainsAny(token, " \t\r\n") {
		platformErr(w, http.StatusBadRequest, "invalid_token", "The Cloudflare API token is missing or too short: paste the API token with DNS edit permission for the site's zone", nil)
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	replaced, err := h.platform.SaveStoreACMEToken(r.Context(), in.ID, req.Use, token)
	switch {
	case errors.Is(err, platformlife.ErrNoEncryptionKey):
		platformErr(w, http.StatusConflict, "no_encryption_key", err.Error(), nil)
		return
	case httpx.WriteError(w, err):
		return
	}
	action := "set"
	if replaced {
		action = "rotated"
	}
	field := "storeAcme"
	if req.Use == platformlife.CertRegistry {
		field = "registryAcme"
	}
	audit.RecordSnapshots(r.Context(), map[string]any{field: map[string]any{"cloudflare": map[string]any{"stored": replaced}}},
		map[string]any{field: map[string]any{"cloudflare": map[string]any{"stored": true, "action": action}}})
	v, err := h.platformView(r, in)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

// platformStoreCA is GET …/object-store-ca: the internal CA certificate (public PEM) a run recorded for
// spec.objectStore.tls.mode internal, for the admin UI's "Download CA". 404 when none is recorded.
func (h *Handler) platformStoreCA(w http.ResponseWriter, r *http.Request) {
	if !h.platformGate(w, r, serviceReadPerm) {
		return
	}
	in, err := h.platform.Get(r.Context(), chi.URLParam(r, "id"))
	if platformStoreErr(w, err) {
		return
	}
	ca, sum := "", ""
	if in.Status.ObjectStore != nil {
		ca, sum = in.Status.ObjectStore.TLSCA, in.Status.ObjectStore.TLSCASum
	}
	if ca == "" {
		platformErr(w, http.StatusNotFound, "not_found", "No internal CA certificate is recorded: apply with tls.mode internal first", nil)
		return
	}
	httpx.OK(w, map[string]any{"ca": ca, "sum": sum})
}
