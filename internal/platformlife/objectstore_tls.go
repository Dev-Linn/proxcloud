package platformlife

// objectstore_tls.go — the certificate source of the services gateway (spec.objectStore.tls):
//   - internal: the gateway chart renders cert-manager objects (SelfSigned Issuer -> CA Certificate -> CA Issuer ->
//     serving Certificate named <tlsSecretName>). A run reads the CA Certificate's public certificate from the s3-ca
//     Secret and records it in status.objectStore.tlsCa/tlsCaSum for the portal's admin path trust and download.
//   - acme-dns-cloudflare: the chart renders the ACME Issuer and the serving Certificate; a run writes the solver's
//     Cloudflare token Secret (s3-acme-cloudflare) from the sealed copy first, and deletes it on leaving acme.
//   - upload: the chart renders no cert-manager objects; the run writes the operator's stored CertStore certificate as
//     the gateway's kubernetes.io/tls Secret before the gateway wave (a fresh gateway needs it to start) and again after
//     the component sync, which replaces whatever a cert-manager mode left in that Secret on a mode switch.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	// storeGatewayCASecret is the internal CA's Secret the gateway chart's CA Certificate writes (tls.crt/tls.key).
	storeGatewayCASecret = "s3-ca"
	// storeACMESecret and storeACMETokenKey are the solver token Secret the run writes in acme-dns-cloudflare mode.
	storeACMESecret   = "s3-acme-cloudflare"
	storeACMETokenKey = "api-token"
)

// gatewayApply is where the gateway's namespace is: the render input's gateway route.
func (x *acq) gatewayNamespace() (string, error) {
	route, err := x.bom.storeGateway()
	if err != nil {
		return "", err
	}
	return route.Namespace, nil
}

// storeTLSPreSync runs before the workload waves: in acme-dns-cloudflare mode it writes the Cloudflare solver token
// Secret into the gateway namespace (from the sealed copy, never logged; the chart's ACME Issuer reads it by name),
// and deletes it in every other mode (leaving acme removes the solver's credential). In upload mode it writes the
// operator's stored certificate as the gateway's TLS Secret: the gateway Deployment mounts it, so on a fresh install
// its Application cannot be Healthy (and the waves cannot reach the post-sync rewrite) without it.
func (x *acq) storeTLSPreSync(ctx context.Context, wl *kamajik8s.Client) error {
	if !x.in.Spec.ObjectStore.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	ns, err := x.gatewayNamespace()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	s := x.in.Spec.ObjectStore
	if s.storeTLSMode() != StoreTLSACMEDnsCF {
		if err := wl.DeleteSecret(ctx, ns, storeACMESecret); err != nil && !kamajik8s.NotFound(err) {
			return classify(CodeWorkloadUnreachable, err)
		}
		if s.storeTLSMode() == StoreTLSUpload {
			return x.writeUploadTLS(ctx, wl, ns, "Nothing was written to the gateway's TLS Secret.")
		}
		return nil
	}
	if why := x.in.ObjectStoreTLSProblems(x.sec, time.Now()); len(why) > 0 {
		return permanent(CodeComponentUnhealthy, "%s. Nothing was written to the gateway's ACME token Secret.", why[0])
	}
	token := x.sec.StoreACME.CloudflareToken
	x.hide(token)
	if err := wl.EnsureNamespace(ctx, ns, map[string]string{"app.kubernetes.io/managed-by": ManagedBy}, nil); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	sec := object("v1", "Secret", ns, storeACMESecret)
	sec["metadata"].(map[string]any)["labels"] = gatewaySecretLabels(x.bom, x.in)
	sec["type"] = "Opaque"
	sec["stringData"] = map[string]any{storeACMETokenKey: token}
	if err := wl.ApplyCore(ctx, "secrets", sec); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	return nil
}

// storeTLSPostSync runs after the workload waves synced: in upload mode it writes the operator's stored CertStore
// certificate as the gateway's kubernetes.io/tls Secret (unconditionally, so a switch from a cert-manager mode rewrites
// what pruning deleted). In internal mode it reads the s3-ca Secret's public certificate and records it in
// status.objectStore.tlsCa/tlsCaSum (the key is never read). Acme and cert-manager renewals are out of band: the
// gateway's sidecar reloads HAProxy when the Secret changes.
func (x *acq) storeTLSPostSync(ctx context.Context, wl *kamajik8s.Client) error {
	if !x.in.Spec.ObjectStore.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	ns, err := x.gatewayNamespace()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	s := x.in.Spec.ObjectStore
	switch s.storeTLSMode() {
	case StoreTLSUpload:
		if err := x.writeUploadTLS(ctx, wl, ns, "Nothing was written to the gateway's TLS Secret."); err != nil {
			return err
		}
		// The internal CA is no longer the authority; clear the recorded CA.
		return x.saveStoreCA(ctx, "", "", StoreTLSUpload)
	case StoreTLSACMEDnsCF:
		return x.saveStoreCA(ctx, "", "", StoreTLSACMEDnsCF)
	case StoreTLSInternal:
		ca, err := readGatewayCA(ctx, wl, ns)
		if err != nil {
			// The CA Certificate may not be issued yet; the Check row reports it, the run does not fail on it.
			return x.saveStoreCA(ctx, "", "", StoreTLSInternal)
		}
		return x.saveStoreCA(ctx, ca, portalCASum(ca), StoreTLSInternal)
	}
	return nil
}

// refreshStoreCA reads the internal CA again at registration when the end of the workload stage recorded none (the CA
// Certificate was not issued yet): the admin path cannot be verified without it, so registration waits for it rather
// than failing on x509 until its deadline. Nothing to do outside internal mode or once a CA is recorded.
func (x *acq) refreshStoreCA(ctx context.Context, wl *kamajik8s.Client) error {
	s := x.in.Spec.ObjectStore
	if !s.enabled() || x.bom.Feature(FeatureObjectStore) == nil || s.CACert != "" || s.storeTLSMode() != StoreTLSInternal || x.in.storeGatewayCA() != "" {
		return nil
	}
	ns, err := x.gatewayNamespace()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	ca, err := readGatewayCA(ctx, wl, ns)
	if err != nil {
		return waiting(CodeComponentUnhealthy, "The gateway's internal CA is not issued yet (%s); registration waits for it to verify the store admin path.", clip(err.Error()))
	}
	return x.saveStoreCA(ctx, ca, portalCASum(ca), StoreTLSInternal)
}

// writeUploadTLS writes the operator's stored CertStore certificate as the gateway's kubernetes.io/tls Secret: before
// the waves so the gateway can become Healthy, and again after them (a switch from a cert-manager mode prunes what
// was there). refusal ends the sentence when no certificate can be written.
func (x *acq) writeUploadTLS(ctx context.Context, wl *kamajik8s.Client, ns, refusal string) error {
	if why := x.in.ObjectStoreTLSProblems(x.sec, time.Now()); len(why) > 0 {
		return permanent(CodeComponentUnhealthy, "%s %s", why[0], refusal)
	}
	cert, key, err := x.sec.Certificates[CertStore].Open(x.r.CertificateKeys, x.in.ID, CertStore)
	if err != nil {
		return permanent(CodeComponentUnhealthy, "The stored gateway certificate does not open with the portal's encryption key (was the key changed?). Upload it again, then Retry.")
	}
	x.hide(key)
	if err := wl.EnsureNamespace(ctx, ns, map[string]string{"app.kubernetes.io/managed-by": ManagedBy}, nil); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	sec := object("v1", "Secret", ns, x.in.Spec.ObjectStore.storeTLSSecretName())
	sec["metadata"].(map[string]any)["labels"] = gatewaySecretLabels(x.bom, x.in)
	sec["type"] = "kubernetes.io/tls"
	sec["stringData"] = map[string]any{"tls.crt": cert, "tls.key": key}
	if err := wl.ApplyCore(ctx, "secrets", sec); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	return nil
}

// saveStoreCA records the certificate source the run applied and the internal CA (PEM and sum), keeping status
// unchanged when they already agree.
func (x *acq) saveStoreCA(ctx context.Context, ca, sum, mode string) error {
	built := &ObjectStoreStatus{TLSMode: mode, TLSCA: ca, TLSCASum: sum}
	if cur := x.in.Status.ObjectStore; cur != nil && *cur == *built {
		return x.check(ctx)
	}
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) {
		st := *built
		in.Status.ObjectStore = &st
	})
}

// readGatewayCA reads the public certificate (tls.crt) of the s3-ca Secret in the gateway namespace: never tls.key.
func readGatewayCA(ctx context.Context, wl *kamajik8s.Client, ns string) (string, error) {
	data, err := wl.GetSecretData(ctx, ns, storeGatewayCASecret)
	if err != nil {
		return "", err
	}
	crt := strings.TrimSpace(string(data["tls.crt"]))
	if !strings.Contains(crt, "BEGIN CERTIFICATE") {
		return "", fmt.Errorf("the %s Secret holds no tls.crt certificate", storeGatewayCASecret)
	}
	return crt + "\n", nil
}

// storeGatewayCAFromStatus is the CA trust a Check row and the portal admin client read from status.
func (in *Installation) storeGatewayCA() string {
	if in.Status.ObjectStore == nil || in.Spec.ObjectStore.storeTLSMode() != StoreTLSInternal {
		return ""
	}
	return in.Status.ObjectStore.TLSCA
}

// storeTrustBundle is the CA bundle the portal verifies the gateway with on the admin path and that the rustfs provider
// row carries: spec.objectStore.caCert when the operator set one, else in internal mode the CA a run recorded.
func (in *Installation) storeTrustBundle() string {
	if s := in.Spec.ObjectStore; s != nil && s.CACert != "" {
		return s.CACert
	}
	return in.storeGatewayCA()
}

// storeTLSChanges are the plan rows of spec.objectStore.tls for an installed platform whose store block is enabled:
// the certificate source change (internal -> acme-dns-cloudflare ...), the CA sum change in internal mode, and the
// warning that a return to internal mints a new CA. Nil when the settings agree with what a run built.
func (in *Installation) storeTLSChanges() []PlanChange {
	s, built := in.Spec.ObjectStore, in.Status.ObjectStore
	if s == nil || !s.Enabled || built == nil || built.TLSMode == "" {
		return nil
	}
	mode := s.storeTLSMode()
	row := PlanChange{Name: "object-store-tls", Class: ClassChart, Stage: stageWorkloadPlatform}
	if len(in.Status.Clusters) > 0 {
		row.Cluster = in.Status.Clusters[0].Name
	}
	if built.TLSMode != mode {
		row.From, row.To = built.TLSMode, mode
		row.Impact = "The gateway's certificate source changes from " + built.TLSMode + " to " + mode + " through the gateway chart's values."
		if built.TLSCASum != "" {
			row.Impact += " The internal CA (" + shortSum(built.TLSCASum) + ") is replaced or no longer served."
		}
		row.Impact += " "
		switch mode {
		case StoreTLSUpload:
			row.Impact += "The apply writes your stored gateway certificate (" + in.Spec.ObjectStore.Host + ") into the gateway's TLS Secret after the sync; the gateway reloads it without a restart."
		case StoreTLSACMEDnsCF:
			row.Impact += "The apply writes the Cloudflare DNS-01 solver token Secret and the chart's ACME Issuer and Certificate request a certificate for " + in.Spec.ObjectStore.Host + " from Let's Encrypt. No restart."
		default:
			row.Impact += "The apply renders a new self-signed CA and serving certificate; existing clients that pinned the old CA must re-import the new CA (Download CA on the settings). No restart."
		}
		return []PlanChange{row}
	}
	if mode == StoreTLSInternal && built.TLSCA == "" {
		row.From, row.To = "no CA recorded", "internal CA"
		row.Impact = "The apply reads the internal CA certificate from the gateway's s3-ca Secret and records it for the portal's admin path trust and Download CA."
		return []PlanChange{row}
	}
	return nil
}

// storeTLSCheckRows are the Check rows object-store-tls and (acme only) object-store-tls-acme. Warn-only, never a
// failure (same convention as CertificatesCheck): a broken certificate keeps serving the last one and no run waits.
func (p Preflight) storeTLSCheckRows(ctx context.Context, b *BOM, in *Installation) []Check {
	s := in.Spec.ObjectStore
	if s == nil || !s.Enabled {
		return nil
	}
	route, err := b.storeGateway()
	if err != nil {
		return nil // objectStoreChecks already reports the missing route
	}
	mode := s.storeTLSMode()
	row := Check{ID: "object-store-tls", Status: CheckOK}
	now := time.Now()
	switch mode {
	case StoreTLSInternal:
		certs, err := p.Workload.ListCRs(ctx, "cert-manager.io", "v1", "certificates", route.Namespace, "")
		cert := findCR(certs, "s3-gateway")
		if err != nil {
			row.Status, row.Message = CheckWarn, "Could not read the gateway's Certificate s3-gateway in "+route.Namespace+": "+err.Error()
			break
		}
		if cert == nil {
			row.Status, row.Message = CheckWarn, "The gateway's Certificate s3-gateway is not on the cluster in "+route.Namespace+" yet: the gateway chart's sync creates it."
			break
		}
		if ready := condition(cert, "Ready"); ready != "True" {
			rc := cond(cert, "Ready")
			why := strings.Trim(str(rc, "reason")+": "+str(rc, "message"), ": ")
			if why == "" {
				why = "Ready " + cmpOr(str(rc, "status"), "not reported") + "; run kubectl describe certificate s3-gateway -n " + route.Namespace
			}
			row.Status, row.Message = CheckWarn, "The gateway's Certificate s3-gateway is not Ready ("+why+"). It keeps serving the last certificate it got."
			break
		}
		msg := "The internal CA and serving certificate for " + s.Host + " are Ready"
		if ca, err := readGatewayCA(ctx, p.Workload, route.Namespace); err == nil {
			sum := portalCASum(ca)
			msg += "; the CA certificate (sha256 " + shortSum(sum) + ") is trusted for https://" + s.Host + " and offered for download. Every client of https://" + s.Host + " must trust it."
			if notAfter, bad := certificateNotAfter(cert); bad == "" && notAfter.Before(now.Add(storeCertRenewWarn)) {
				row.Status = CheckWarn
				row.Message = msg + " The serving certificate expires on " + notAfter.UTC().Format(time.DateOnly) + "."
				break
			}
		} else {
			row.Status, row.Message = CheckWarn, "The CA certificate of the internal mode could not be read from "+storeGatewayCASecret+": "+err.Error()
			break
		}
		row.Message = msg
	case StoreTLSUpload:
		var c *OperatorCertificate
		if p.Certificates != nil {
			c = p.Certificates[CertStore]
		}
		if c == nil {
			row.Status, row.Message = CheckWarn, "No gateway certificate of yours is stored for "+s.Host+": upload one (PUT …/certificates/"+CertStore+") and apply."
			break
		}
		if !now.Before(c.NotAfter) {
			row.Status, row.Message = CheckWarn, fmt.Sprintf("Your gateway certificate expired on %s: upload a new one and apply.", c.NotAfter.UTC().Format(time.DateOnly))
			break
		}
		if c.NotAfter.Sub(now) < storeCertRenewWarn {
			row.Status, row.Message = CheckWarn, fmt.Sprintf("Your gateway certificate expires on %s: upload a new one before then.", c.NotAfter.UTC().Format(time.DateOnly))
			break
		}
		row.Message = "The gateway serves your uploaded certificate for " + s.Host + ", valid until " + c.NotAfter.UTC().Format(time.DateOnly) + "."
	case StoreTLSACMEDnsCF:
		row.Status, row.Message = CheckOK, "The gateway certificate for "+s.Host+" is issued by ACME DNS-01 (Cloudflare)."
	}
	out := []Check{row}
	if mode == StoreTLSACMEDnsCF {
		acme := Check{ID: "object-store-tls-acme", Status: CheckOK}
		certs, err := p.Workload.ListCRs(ctx, "cert-manager.io", "v1", "certificates", route.Namespace, "")
		cert := findCR(certs, "s3-gateway")
		switch {
		case err != nil:
			acme.Status, acme.Message = CheckWarn, "Could not read the gateway's ACME Certificate s3-gateway in "+route.Namespace+": "+err.Error()
		case cert == nil:
			acme.Status, acme.Message = CheckWarn, "The gateway's ACME Certificate s3-gateway is not on the cluster in "+route.Namespace+" yet."
		case condition(cert, "Ready") != "True":
			rc := cond(cert, "Ready")
			why := strings.Trim(str(rc, "reason")+": "+str(rc, "message"), ": ")
			if why == "" {
				why = "no reason reported; run kubectl describe challenge -n " + route.Namespace
			}
			acme.Status, acme.Message = CheckWarn, "ACME DNS-01 for "+s.Host+" is not Ready: "+why+". Read the solver error with kubectl describe challenge -n "+route.Namespace+", then fix the Cloudflare token or DNS and the renewal retries."
		default:
			if notAfter, bad := certificateNotAfter(cert); bad == "" && notAfter.Before(now.Add(storeCertRenewWarn)) {
				acme.Status, acme.Message = CheckWarn, "The ACME certificate for "+s.Host+" expires on "+notAfter.UTC().Format(time.DateOnly)+". cert-manager renews it before then."
			} else {
				acme.Message = "The ACME DNS-01 challenge for " + s.Host + " succeeded and the certificate is Ready."
			}
		}
		out = append(out, acme)
	}
	return out
}

const storeCertRenewWarn = 30 * 24 * time.Hour

// certificateNotAfter reads the leaf certificate's NotAfter from the Certificate CR's status.notAfter (RFC3339).
func certificateNotAfter(cert map[string]any) (time.Time, string) {
	raw := str(cert, "status", "notAfter")
	if raw == "" {
		return time.Time{}, "no status.notAfter"
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, "status.notAfter is not RFC3339"
	}
	return t, ""
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// findCR finds the object named name in a ListCRs result (nil when absent).
func findCR(list []map[string]any, name string) map[string]any {
	for _, o := range list {
		if str(o, "metadata", "name") == name {
			return o
		}
	}
	return nil
}

// gatewaySecretLabels are the labels the run puts on the gateway's Secrets: managed-by, the installation and the
// release, and the gateway component (labels without the full render input).
func gatewaySecretLabels(b *BOM, in *Installation) map[string]any {
	return map[string]any{
		"app.kubernetes.io/managed-by":       ManagedBy,
		"proxcloud.io/platform-installation": in.ID,
		"proxcloud.io/bom-release":           b.Release,
		"proxcloud.io/component":             servicesGateway,
	}
}
