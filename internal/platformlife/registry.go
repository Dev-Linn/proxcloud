package platformlife

// registry.go — spec.registry: the platform's container registry (deploy/charts/proxcloud-registry: Zot behind the
// product's own front, on a volume of its own). One optional, stateful component of the BOM, feature "registry". An
// installation whose settings do not ask for it renders what it rendered before. Here are the rules, the renders, the plan
// and the Check rows; what a run does is registry_run.go.
//
// Once a run took the registry on (Status.Registry) it stays in the settings with its size, and once its provider is
// registered with its host name and address as well: the name is in every image name customers write down, and the
// firewall of the sandbox machines opens the address.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/registry"
)

const (
	// FeatureRegistry is the feature, the name and the namespace of the registry's component. The chart runs in no other
	// namespace.
	FeatureRegistry = "registry"
	registryChart   = "proxcloud-registry"
	registryClass   = "std-registry"  // the chart's StorageClass
	registryClaim   = "registry-data" // and its claim

	// CertRegistry is the use of the registry's own certificate: the exact host spec.registry.host.
	CertRegistry = "registry"

	registryTLSSecret  = "registry-tls"             // the chart's tls.secretName
	registryACMESecret = "registry-acme-cloudflare" // the chart's solver reads storeACMETokenKey there

	// registryDiskMBps and registryDiskIOPS limit the registry's disk: the control planes of the platform and of every
	// customer's cluster write to the same storage. A StorageClass is immutable, so a run records what it built with
	// (RegistryStatus) and renders from that: another figure here is for new registries. Not measured under load yet.
	registryDiskMBps, registryDiskIOPS = 100, 1000

	registryQuotaGiB    = 10 // of a project, when the settings name none
	registryHeadroomPct = 15 // what the volume leaves free on the storage
)

// RegistrySpec is spec.registry.
type RegistrySpec struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host,omitempty"`    // registry.<site domain>, as customers name their images
	Address string `json:"address,omitempty"` // an IPv4 address of the MetalLB range
	SizeGiB int    `json:"sizeGiB,omitempty"` // the volume of the images, on the boot storage
	// DefaultQuotaGiB is what one project may store; 0 = 10. At most half the volume, or one project could stop the others.
	DefaultQuotaGiB int `json:"defaultQuotaGiB,omitempty"`
	// PortalURL is the portal's API as the registry reaches it, https://host[:port]; the save fills in the portal's own
	// PROXCLOUD_SELF_API_BASE_URL when it is empty. PortalCA is the PEM certificate the registry trusts it by when no
	// public authority signed it.
	PortalURL string `json:"portalURL,omitempty"`
	PortalCA  string `json:"portalCA,omitempty"`
	// TLS is acme-dns-cloudflare (also without a mode) or upload. There is no CA of the platform's own here: every laptop,
	// CI machine and cluster node that pulls would need it.
	TLS *StoreTLS `json:"tls,omitempty"`
}

func (r *RegistrySpec) enabled() bool { return r != nil && r.Enabled }

func (r *RegistrySpec) tlsMode() string {
	if r == nil || r.TLS == nil || r.TLS.Mode == "" {
		return StoreTLSACMEDnsCF
	}
	return r.TLS.Mode
}

func (r *RegistrySpec) quotaGiB() int { return cmp.Or(r.DefaultQuotaGiB, registryQuotaGiB) }

// RegistryStatus is what a run built for spec.registry. It is written before the first object of the registry is on the
// cluster, and again when the registry runs with the settings (Applied).
type RegistryStatus struct {
	Host      string `json:"host"`
	Address   string `json:"address"`
	SizeGiB   int    `json:"sizeGiB"`
	Storage   string `json:"storage"` // the Proxmox storage of the class, with its two limits
	DiskMBps  int    `json:"diskMBps"`
	DiskIOPS  int    `json:"diskIOPS"`
	TLSMode   string `json:"tlsMode"`
	QuotaGiB  int    `json:"defaultQuotaGiB"` // what the provider was given: it is no value of the chart. 0 before it is registered
	PortalURL string `json:"portalURL"`
	PortalCA  string `json:"portalCA,omitempty"` // the sha256 of the portalCA, as in FunctionsStatus
	Applied   bool   `json:"applied,omitempty"`
	// Sandboxes: a run has opened the firewall of every sandbox machine for the registry. The opening stays from then on,
	// with functions or without: taking it away would refuse sandboxes until every machine had changed again.
	Sandboxes bool `json:"sandboxes,omitempty"`
}

// registered: a run has given this registry's provider its settings, and customers may use it. Not whether there is a
// provider: a Remove leaves the row, disabled, for the next install.
func (st *RegistryStatus) registered() bool { return st != nil && st.QuotaGiB > 0 }

// RegistrySecrets are the registry's part of the installation's secrets, each sealed; no route returns one.
type RegistrySecrets struct {
	SigningKey string `json:"signingKey,omitempty"` // Ed25519, PKCS#8 PEM: signs the passes; the registry has the public key
	PullKey    string `json:"pullKey,omitempty"`    // 32 random bytes, base64: derives the functions' pull passwords
	// CloudflareToken is the registry's own token for the DNS-01 solver. "" = the one of the S3 gateway (Secrets.StoreACME).
	CloudflareToken string `json:"cloudflareToken,omitempty"`
}

// registryToken is the Cloudflare token of the registry's certificate: its own, else the S3 gateway's.
func (sec *Secrets) registryToken() string {
	switch {
	case sec == nil:
	case sec.Registry != nil && sec.Registry.CloudflareToken != "":
		return sec.Registry.CloudflareToken
	case sec.StoreACME != nil:
		return sec.StoreACME.CloudflareToken
	}
	return ""
}

// newRegistryKeys fills in the keys s does not hold.
func newRegistryKeys(s *RegistrySecrets) (*RegistrySecrets, error) {
	out := RegistrySecrets{}
	if s != nil {
		out = *s
	}
	if out.SigningKey == "" {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		out.SigningKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}
	if out.PullKey == "" {
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		out.PullKey = base64.StdEncoding.EncodeToString(b[:])
	}
	return &out, nil
}

func (s *RegistrySecrets) key() (ed25519.PrivateKey, error) {
	if s == nil || s.SigningKey == "" {
		return nil, errors.New("the registry has no signing key yet")
	}
	block, _ := pem.Decode([]byte(s.SigningKey))
	if block == nil {
		return nil, errors.New("the registry's signing key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("the registry's signing key is not an Ed25519 key")
	}
	return key, nil
}

// publicKey is what the chart gets of the signing key; "" before a run made it.
func (s *RegistrySecrets) publicKey() string {
	key, err := s.key()
	if err != nil {
		return ""
	}
	der, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		return ""
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// The chart's own patterns (values.schema.json): what they refuse would fail only in ArgoCD.
var (
	registryHostRE   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*\.[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	registryPortalRE = regexp.MustCompile(`^https://(((25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])|([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)*[a-z]([-a-z0-9]{0,61}[a-z0-9])?)(:([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?$`)
)

func registryHostOK(host string) bool { return len(host) <= 253 && registryHostRE.MatchString(host) }

// certificatesPEM is ca as nothing but certificate blocks; false when it holds anything else, or no certificate.
func certificatesPEM(ca string) (string, bool) {
	if len(ca) > maxPortalCA {
		return "", false
	}
	var out bytes.Buffer
	rest := []byte(ca)
	for {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if _, err := x509.ParseCertificate(b.Bytes); b.Type != "CERTIFICATE" || err != nil {
			return "", false
		}
		_ = pem.Encode(&out, &pem.Block{Type: b.Type, Bytes: b.Bytes})
	}
	return out.String(), out.Len() > 0 && strings.TrimSpace(string(rest)) == ""
}

// validateRegistry checks spec.registry on its own. On a save (stored is set) an address that is new to the block must
// also be free of what a run gave to somebody else.
func (in *Installation) validateRegistry(bad func(string, ...any), stored *Spec, field string, lbs addrRange, lbsOK bool) {
	r := in.Spec.Registry
	if !r.enabled() {
		return
	}
	if !registryHostOK(r.Host) {
		bad("spec.registry.host %q is not a DNS name in lower case, such as registry.example.org", r.Host)
	} else if s := in.Spec.ObjectStore; s.enabled() && s.Host == r.Host {
		bad("spec.registry.host %s is spec.objectStore.host: each has an address and a name of its own", r.Host)
	}
	addr, err := netip.ParseAddr(r.Address)
	taken := in.Spec.registryAddressTaken(r.Address)
	if taken == "" && stored != nil && (!stored.Registry.enabled() || stored.Registry.Address != r.Address) {
		taken = in.Status.storeGatewayTaken(r.Address)
	}
	switch {
	case err != nil || !addr.Is4():
		bad("spec.registry.address %q is not an IPv4 address", r.Address)
	case lbsOK && !lbs.contains(addr):
		bad("spec.registry.address %s is outside %s.metallbRange %s: MetalLB announces only addresses of that range", addr, field, in.Spec.Clusters[0].MetalLBRange)
	case taken != "":
		bad("spec.registry.address %s is already %s: the registry needs an address of its own in the load balancer range", addr, taken)
	}
	if r.SizeGiB < 1 || r.SizeGiB > 65536 {
		bad("spec.registry.sizeGiB %d is not from 1 to 65536 GiB", r.SizeGiB)
	} else if q := r.quotaGiB(); q < 1 || 2*q > r.SizeGiB {
		bad("spec.registry.defaultQuotaGiB %d: from 1 to half of sizeGiB (%d GiB), or one project could stop the pushes of all others", q, r.SizeGiB)
	}
	if !registryPortalRE.MatchString(r.portalURL()) {
		bad("spec.registry.portalURL %q is not the portal's API as the registry reaches it, https://host[:port] without a path (the save fills in PROXCLOUD_SELF_API_BASE_URL when that is set)", shownURL(r.PortalURL))
	}
	if _, ok := certificatesPEM(r.PortalCA); r.PortalCA != "" && !ok {
		bad("spec.registry.portalCA is not PEM certificates and nothing else (at most %d KiB): give the certificate that signed the portal's, or leave it empty for a publicly trusted one", maxPortalCA>>10)
	}
	email := r.TLS.acmeEmail()
	switch mode := r.tlsMode(); {
	case mode == StoreTLSUpload && email != "":
		bad("spec.registry.tls.acmeEmail: only mode %s uses an email address. Remove it for mode upload", StoreTLSACMEDnsCF)
	case mode == StoreTLSACMEDnsCF && (len(email) > 254 || !validACMEEmail.MatchString(email)):
		bad("spec.registry.tls.acmeEmail: mode %s needs a contact email address for the ACME account, such as ops@example.org", StoreTLSACMEDnsCF)
	case mode != StoreTLSUpload && mode != StoreTLSACMEDnsCF:
		bad("spec.registry.tls.mode %q: must be %s or %s. A registry needs a publicly trusted certificate: every laptop, CI machine and cluster node that pulls verifies it, so a CA of the platform's own is not offered", mode, StoreTLSACMEDnsCF, StoreTLSUpload)
	}
}

func (r *RegistrySpec) portalURL() string { return strings.TrimSuffix(r.PortalURL, "/") }

// registryAddressTaken names the setting that gives ip to somebody else, "" when none does.
func (s Spec) registryAddressTaken(ip string) string {
	if st := s.ObjectStore; st.enabled() && st.GatewayIP == ip {
		return "spec.objectStore.gatewayIP"
	}
	return s.storeGatewayTaken(ip)
}

// KeepRegistry makes a spec sent for an installed platform keep the stored block when it names none, as KeepDatabases
// does.
func KeepRegistry(old, next *Spec) {
	if next.Registry == nil {
		next.Registry = old.Registry
	}
}

// RegistryProblems is why the installation's BOM cannot build the registry the settings ask for, or nil. The save and the
// Check's spec row ask here, as for DatabaseProblems.
func (in *Installation) RegistryProblems() []string {
	bom, err := bomOf(in)
	if err != nil || !in.Spec.Registry.enabled() || bom.Feature(FeatureRegistry) != nil {
		return nil
	}
	why := fmt.Sprintf("spec.registry: the platform's BOM (release %s) has no container registry. ", bom.Release)
	if cur, err := Current(); err == nil && cur.Release != bom.Release && cur.Feature(FeatureRegistry) != nil {
		return []string{why + "Upgrade the platform to release " + cur.Release + " first, then turn it on"}
	}
	return []string{why + "Leave the block out, or set enabled false"}
}

// RegistryTLSProblems is why the registry's certificate cannot be had with what is stored in sec, or nil. The save, the
// Check's spec row and the run ask it.
func (in *Installation) RegistryTLSProblems(sec *Secrets, now time.Time) []string {
	r := in.Spec.Registry
	if !r.enabled() {
		return nil
	}
	switch r.tlsMode() {
	case StoreTLSUpload:
		c := sec.CertificateOf(CertRegistry)
		if c == nil {
			return []string{"spec.registry.tls.mode upload: no certificate of yours is stored for the registry. Upload one for " + r.Host +
				" (PUT …/certificates/" + CertRegistry + ", which takes the host of the saved block: save it with enabled false when there is none yet), then save tls.mode upload"}
		}
		if why := certificateRefusal(c.LBCertificate, false, r.Host, true, now); why != "" {
			return []string{fmt.Sprintf("spec.registry.tls.mode upload: the stored certificate (%s) cannot serve the registry. %s", c.Fingerprint[:min(12, len(c.Fingerprint))], why)}
		}
	case StoreTLSACMEDnsCF:
		if sec.registryToken() == "" {
			return []string{"spec.registry.tls.mode " + StoreTLSACMEDnsCF + ": no Cloudflare API token is stored for the zone of " + r.Host +
				". Set one (PUT …/store-acme-token with use " + CertRegistry + "), or upload a certificate"}
		}
	}
	return nil
}

// publicRoots are the roots an uploaded registry certificate is verified with; nil = the system's. Tests set it.
var publicRoots *x509.CertPool

// notPublic is why chainPEM (the server's certificate first) is no publicly trusted one, "" when it is.
func notPublic(chainPEM string, now time.Time) string {
	var leaf *x509.Certificate
	between := x509.NewCertPool()
	for rest := []byte(chainPEM); ; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return "A certificate of the chain cannot be read"
		}
		if leaf == nil {
			leaf = c
		} else {
			between.AddCert(c)
		}
	}
	if leaf == nil {
		return "There is no certificate"
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: publicRoots, Intermediates: between, CurrentTime: now}); err != nil {
		return "The certificate is not publicly trusted (" + clip(err.Error()) + "). Docker on every laptop, CI machine and cluster node verifies the registry, so a certificate of a private CA does not do: " +
			"take one of a public authority, with its intermediates after it, or tls.mode " + StoreTLSACMEDnsCF + ", which works for a private address too"
	}
	return ""
}

// registryFixed names what of a registry a run took on may not change in this release.
func registryFixed(old, next *Installation) []string {
	st, r := old.Status.Registry, next.Spec.Registry
	if st == nil {
		return nil
	}
	if !r.enabled() {
		return []string{"spec.registry (a run has started to build the registry, and this release does not switch one off: its volume holds the images)"}
	}
	var out []string
	if r.SizeGiB != st.SizeGiB && (st.Applied || old.registryMade()) {
		out = append(out, fmt.Sprintf("spec.registry.sizeGiB (a run made the volume with %d GiB, and this release does not change its size)", st.SizeGiB))
	}
	if !st.registered() {
		return out
	}
	if r.Host != st.Host {
		out = append(out, "spec.registry.host (it is "+st.Host+" in the names of the images customers use)")
	}
	if r.Address != st.Address {
		out = append(out, "spec.registry.address (it is "+st.Address+" in DNS and in the firewall of the sandbox machines)")
	}
	return out
}

// registryMade: a run has recorded the registry's volume.
func (in *Installation) registryMade() bool {
	return slices.ContainsFunc(in.Status.Volumes, func(v Volume) bool { return v.Component == FeatureRegistry })
}

func registryProviderID(in *Installation) string {
	if p := in.Status.Providers; p != nil {
		return p.Registry
	}
	return ""
}

// registryWanted is the record of the registry the settings ask for. What an immutable StorageClass holds comes from the
// record of the one that was built.
func (in *Installation) registryWanted() RegistryStatus {
	r := in.Spec.Registry
	out := RegistryStatus{Host: r.Host, Address: r.Address, SizeGiB: r.SizeGiB, Storage: in.Spec.Storage.Boot, DiskMBps: registryDiskMBps, DiskIOPS: registryDiskIOPS,
		TLSMode: r.tlsMode(), QuotaGiB: r.quotaGiB(), PortalURL: r.portalURL(), PortalCA: portalCASum(r.PortalCA), Applied: true}
	if st := in.Status.Registry; st != nil {
		out.Storage, out.DiskMBps, out.DiskIOPS, out.Sandboxes = st.Storage, st.DiskMBps, st.DiskIOPS, st.Sandboxes
	}
	return out
}

// registryChanges are the plan rows of an installed platform for its registry: the first build, and what the settings
// change of the one that runs. b is the BOM the next apply runs.
func (in *Installation) registryChanges(b *BOM) []PlanChange {
	r, st := in.Spec.Registry, in.Status.Registry
	c := b.Feature(FeatureRegistry)
	if !r.enabled() || c == nil {
		return nil
	}
	wave := c.Wave
	row := PlanChange{Cluster: ClusterName, Name: "registry", Class: ClassChart, Stage: stageWorkloadPlatform, Wave: &wave}
	if !st.registered() || !st.Applied {
		row.Class, row.To = ClassAdded, fmt.Sprintf("%s at %s, %d GiB", r.Host, r.Address, r.SizeGiB)
		row.Impact = "The run installs the container registry on the system machines, with a volume of its own, and registers its provider; spec.tenants.attach applies to it. " +
			"No machine is replaced and no pod of a customer restarts. The name, the address and the size cannot be changed afterwards, and it cannot be switched off."
		if in.Spec.functions() != nil {
			row.Impact += " The firewall of each sandbox machine gets one more opening, " + r.Address + " port 443. Functions and sandboxes start all the while."
		}
		return []PlanChange{row}
	}
	want := in.registryWanted()
	if want == *st {
		return nil
	}
	var from, to, impact []string
	change := func(what, a, b string) {
		if a != b {
			from, to = append(from, what+" "+cmp.Or(a, "none")), append(to, what+" "+cmp.Or(b, "none"))
		}
	}
	change("host", st.Host, want.Host)
	change("address", st.Address, want.Address)
	change("portalURL", st.PortalURL, want.PortalURL)
	change("portalCA", shortSum(st.PortalCA), shortSum(want.PortalCA))
	if len(to) > 0 {
		impact = append(impact, "The registry's pod is replaced: pushes and pulls fail until it is back. Containers that run go on.")
	}
	change("quota", fmt.Sprintf("%d GiB", st.QuotaGiB), fmt.Sprintf("%d GiB", want.QuotaGiB))
	if st.QuotaGiB != want.QuotaGiB {
		impact = append(impact, "The new quota holds for every project within five minutes. Nothing is deleted: a project above it can pull and not push.")
	}
	change("certificate", st.TLSMode, want.TLSMode)
	switch {
	case st.TLSMode == want.TLSMode:
	case want.TLSMode == StoreTLSUpload:
		impact = append(impact, "The run deletes the objects that renew the certificate and writes yours in its place. From then on you upload each renewal.")
	default:
		impact = append(impact, "The registry serves your certificate until the first one from Let's Encrypt is there.")
	}
	row.From, row.To, row.Impact = strings.Join(from, ", "), strings.Join(to, ", "), strings.Join(impact, " ")
	return []PlanChange{row}
}

// RenderRegistry is spec.registry as the renderers read it.
type RenderRegistry struct {
	RegistryStatus
	PortalCA  string // the PEM
	ACMEEmail string
	PublicKey string
}

func (in *Installation) renderRegistry(sec *Secrets) *RenderRegistry {
	if !in.Spec.Registry.enabled() {
		return nil
	}
	ca, _ := certificatesPEM(in.Spec.Registry.PortalCA)
	out := &RenderRegistry{RegistryStatus: in.registryWanted(), PortalCA: ca, ACMEEmail: in.Spec.Registry.TLS.acmeEmail()}
	if sec != nil {
		out.PublicKey = sec.Registry.publicKey()
	}
	return out
}

// registryChartValues are the chart's values. The key is "" only in a render that is not applied: stage 9 makes it before
// it renders (registryKeys), and the chart refuses to render without one.
func registryChartValues(r *RenderRegistry) map[string]any {
	tls := map[string]any{"mode": r.TLSMode, "secretName": registryTLSSecret}
	if r.TLSMode == StoreTLSACMEDnsCF {
		tls["acmeEmail"] = r.ACMEEmail
	}
	return map[string]any{
		"enabled": true, "host": r.Host, "address": r.Address, "portalURL": r.PortalURL, "portalCA": r.PortalCA, "passPublicKey": r.PublicKey, "tls": tls,
		"storage": map[string]any{"proxmoxStorage": r.Storage, "sizeGiB": r.SizeGiB, "diskMBps": r.DiskMBps, "diskIOPS": r.DiskIOPS},
	}
}

// RegistryProviderBody is the POST /admin/service body of the registry's provider. functions: every sandbox machine can
// reach the registry, so functions may run its images.
func RegistryProviderBody(in RenderInput, keys *RegistrySecrets, functions bool) map[string]any {
	return map[string]any{
		"name": in.Name + " Registry", "type": "CLOUD", "status": "PUBLIC",
		"config": map[string]any{
			"provider": "registry", "region": in.Region, "regions": map[string]any{in.Region: map[string]any{"displayName": in.RegionName}},
			"services":            map[string]any{"registry": map[string]any{in.Region: true}},
			"registry":            map[string]any{"host": in.Registry.Host, "defaultQuotaGiB": in.Registry.QuotaGiB, "functions": functions},
			"attachToNewProjects": false,
			ProviderMarker:        in.ID,
		},
		"secret": map[string]any{"signingKey": keys.SigningKey, "pullKey": keys.PullKey},
	}
}

// RegistryHostTaken is why installation cannot have a registry at host, "" when it can: a provider row of another one has
// it. The token service finds the registry by its host alone and signs for none when two rows have it
// (externalservice.RegistryByHost), a disabled one included, as a Remove leaves it.
func RegistryHostTaken(rows []map[string]any, installation, host string) string {
	for _, row := range rows {
		if str(row, "config", "provider") == "registry" && str(row, "config", "registry", "host") == host && str(row, "config", ProviderMarker) != installation {
			return fmt.Sprintf("the provider %q (%s) has the registry host %s already, and logins to both would fail. Choose another spec.registry.host, or delete that provider if its registry is gone",
				str(row, "name"), str(row, "status"), host)
		}
	}
	return ""
}

// ---- the registry from the portal's side --------------------------------------------------------------

// errRegistryPortal: the registry serves and gets no answer from the portal.
var errRegistryPortal = errors.New("the registry answers, and gets no answer from the portal")

// registryClient asks the registry at address, whatever DNS says of its name. roots nil = the system's.
func registryClient(address string, roots *x509.CertPool) *http.Client {
	return &http.Client{Timeout: 20 * time.Second, // the front waits 15 seconds for the portal
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
			}}}
}

// noRegistryToken has the shape of a registry token and is none: the front hands it to the portal, which refuses it.
var noRegistryToken = "pcr_" + strings.Repeat("0", 40)

// askRegistry proves that the registry serves host with a certificate the portal's machine trusts, and that it reaches the
// portal's token service: both refuse a request without a login. It answers when the served certificate ends.
func askRegistry(ctx context.Context, c *http.Client, host string) (ends time.Time, err error) {
	for _, path := range []string{"/v2/", "/token?service=" + url.QueryEscape(host)} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
		if err != nil {
			return ends, err
		}
		if path != "/v2/" {
			req.SetBasicAuth("check", noRegistryToken)
		}
		res, err := c.Do(req)
		if err != nil {
			return ends, err
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		_ = res.Body.Close()
		if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
			ends = res.TLS.PeerCertificates[0].NotAfter
		}
		switch {
		case res.StatusCode == http.StatusUnauthorized:
		case path != "/v2/":
			return ends, fmt.Errorf("%w (%d: %s)", errRegistryPortal, res.StatusCode, clip(oneLine(string(body))))
		default:
			return ends, fmt.Errorf("https://%s/v2/ answers %d, not the 401 that starts a login", host, res.StatusCode)
		}
	}
	return ends, nil
}

// registryVolumeUse is the registry's volume as the front measures it (GET /usage). FreeShare, 0 to 1, is what stops pushes
// when it is low: of the bytes or of the inodes, whichever has less left.
type registryVolumeUse struct {
	SizeBytes int64    `json:"sizeBytes"`
	FreeBytes int64    `json:"freeBytes"`
	FreeShare *float64 `json:"freeShare"`
}

func registryUsed(ctx context.Context, c *http.Client, host string, keys *RegistrySecrets) (registryVolumeUse, error) {
	var u struct {
		Volume registryVolumeUse `json:"volume"`
	}
	key, err := keys.key()
	if err != nil {
		return u.Volume, err
	}
	pass, _, err := registry.Sign(key, registry.Claims{Subject: "portal", Audience: host, Portal: registry.PortalClaim{Kind: registry.KindPortal}}, time.Now(), nil)
	if err != nil {
		return u.Volume, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/usage", nil)
	if err != nil {
		return u.Volume, err
	}
	req.Header.Set("Authorization", "Bearer "+pass)
	res, err := c.Do(req)
	if err != nil {
		return u.Volume, err
	}
	defer func() { _ = res.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&u); res.StatusCode != http.StatusOK || err != nil || u.Volume.SizeBytes <= 0 || u.Volume.FreeShare == nil {
		return u.Volume, fmt.Errorf("https://%s/usage answers %d without the volume's size", host, res.StatusCode)
	}
	return u.Volume, nil
}

// What a run and the Check ask of the registry; tests replace them.
var (
	probeRegistry = func(ctx context.Context, host, address string) (time.Time, error) {
		return askRegistry(ctx, registryClient(net.JoinHostPort(address, "443"), nil), host)
	}
	usedOfRegistry = func(ctx context.Context, host, address string, keys *RegistrySecrets) (registryVolumeUse, error) {
		return registryUsed(ctx, registryClient(net.JoinHostPort(address, "443"), nil), host, keys)
	}
	lookupHost = net.DefaultResolver.LookupHost
)

// ---- Check -------------------------------------------------------------------------------------------

// registryHolders names the LoadBalancer Services of the platform cluster that have the registry's address and are not
// the registry's own nor one this apply takes it from (ArgoCD at another address, sandbox-proxy switched off).
func (in *Installation) registryHolders(svcs []map[string]any) []string {
	ip := in.Spec.Registry.Address
	var out []string
	for _, s := range svcs {
		ns, name := str(s, "metadata", "namespace"), str(s, "metadata", "name")
		if str(s, "spec", "type") != "LoadBalancer" || !serviceHolds(s, ip) || ns == FeatureRegistry && name == FeatureRegistry {
			continue
		}
		if (ns == argoNamespace && name == argoServer || ns == sandboxNamespace && name == "sandbox-proxy" && in.Spec.sandboxMode() == "") && in.Spec.registryAddressTaken(ip) == "" {
			continue
		}
		out = append(out, ns+"/"+name)
	}
	return out
}

func registryHeld(ip string, holders []string) string {
	return fmt.Sprintf("spec.registry.address %s is taken: Service %s of the platform cluster has it, so the registry would get no address. "+
		"Free the address (move or delete that Service) or choose another one, then apply again.", ip, strings.Join(holders, ", "))
}

// registryChecks are the Check rows of a registry the settings ask for. Only what stops a registry that is not built yet
// is a failure: a run must be able to repair one that is.
func (p Preflight) registryChecks(ctx context.Context, in *Installation) []Check {
	r, st := in.Spec.Registry, in.Status.Registry
	if !r.enabled() {
		return nil
	}
	built := st.registered()
	out := []Check{{ID: "registry-copy", Status: CheckWarn, Message: "The images are on one disk of the platform's own storage. There is no copy outside the host: if that storage is lost, so are they."}}
	if p.Workload != nil && st == nil {
		c := Check{ID: "registry-namespace", Status: CheckOK, Message: "Namespace " + FeatureRegistry + " and StorageClass " + registryClass + " are free on the platform cluster."}
		if why, err := registryInTheWay(ctx, p.Workload); err != nil {
			c.Status, c.Message = CheckWarn, "Could not read whether namespace "+FeatureRegistry+" and StorageClass "+registryClass+" are free on the platform cluster: "+err.Error()
		} else if why != "" {
			c.Status, c.Message = CheckFail, why
		}
		out = append(out, c)
	}
	if p.Workload != nil && !built {
		c := Check{ID: "registry-address", Status: CheckOK, Message: "No other Service of the platform cluster has the registry's address " + r.Address + "."}
		if svcs, err := p.Workload.ListServicesAllNamespaces(ctx); err != nil {
			c.Status, c.Message = CheckWarn, "Could not read the platform cluster's Services, so whether another one has the registry's address "+r.Address+" is not known: "+err.Error()
		} else if holders := in.registryHolders(svcs); len(holders) > 0 {
			c.Status, c.Message = CheckFail, registryHeld(r.Address, holders)
		}
		out = append(out, c)
	}
	out = append(out, p.registryDNS(ctx, r))
	// A volume an earlier run made, also one that failed further on, is taken from the free space already.
	if c := p.registrySpace(ctx, in, built || in.registryMade()); c != nil {
		out = append(out, *c)
	}
	now := time.Now()
	if !built {
		if c := p.Certificates[CertRegistry]; r.tlsMode() == StoreTLSUpload && c != nil && c.NotAfter.Sub(now) < storeCertRenewWarn {
			out = append(out, Check{ID: "registry-tls", Status: CheckWarn, Message: fmt.Sprintf("Your certificate for %s ends on %s: upload a new one before then.", r.Host, c.NotAfter.UTC().Format(time.DateOnly))})
		}
		return out
	}
	ready := Check{ID: "registry-ready", Status: CheckOK, Message: "The registry answers at https://" + st.Host + " and reaches the portal."}
	cert := Check{ID: "registry-tls", Status: CheckOK}
	ends, err := probeRegistry(ctx, st.Host, st.Address)
	var untrusted *tls.CertificateVerificationError
	switch {
	case errors.As(err, &untrusted):
		ready.Status, ready.Message = CheckWarn, "The registry answers at "+st.Address+" with a certificate that does not verify, so no client can log in (row registry-tls)."
		cert.Status, cert.Message = CheckWarn, "The certificate the registry serves for "+st.Host+" does not verify with the system's roots: "+clip(untrusted.Err.Error())+"."
	case errors.Is(err, errRegistryPortal):
		ready.Status, ready.Message = CheckWarn, "Nobody can log in to the registry: "+clip(err.Error())+". It asks the portal at "+st.PortalURL+" (spec.registry.portalURL), from the platform cluster's system machines."
	case err != nil:
		ready.Status, ready.Message = CheckWarn, "The registry does not answer the portal at "+st.Address+": "+clip(err.Error())+". Pushes and pulls fail while it is away; containers that run go on."
	}
	if cert.Message == "" && !ends.IsZero() {
		cert.Message = "The registry's certificate for " + st.Host + " is publicly trusted and ends on " + ends.UTC().Format(time.DateOnly) + "."
		if ends.Sub(now) < storeCertRenewWarn {
			cert.Status = CheckWarn
			if st.TLSMode == StoreTLSUpload {
				cert.Message += " Upload a new one and apply before then."
			} else {
				cert.Message += " cert-manager should have renewed it by now: read the reason with kubectl describe certificate,challenge -n " + FeatureRegistry + " on the platform cluster."
			}
		}
	}
	out = append(out, ready)
	if cert.Message != "" {
		out = append(out, cert)
	}
	if err != nil {
		return out
	}
	volume := Check{ID: "registry-volume", Status: CheckOK}
	switch use, err := usedOfRegistry(ctx, st.Host, st.Address, p.Registry); {
	case err != nil:
		volume.Status, volume.Message = CheckWarn, "How full the registry's volume is could not be read: "+clip(err.Error())+"."
	default:
		free := float64(use.FreeBytes) / float64(use.SizeBytes)
		volume.Message = fmt.Sprintf("%.0f %% of the registry's %d GiB are in use.", 100-free*100, st.SizeGiB)
		if *use.FreeShare < 0.2 {
			volume.Status = CheckWarn
			if *use.FreeShare < free-0.01 { // the rest of the bytes cannot be used
				volume.Message += fmt.Sprintf(" It runs out of files first: %.0f %% of the files it can hold (inodes) are there, many small images make them.", 100-*use.FreeShare*100)
			}
			volume.Message += " With less than 10 % free no new push begins; one that runs may finish, and pulls go on. Ask the projects to delete images, or lower the default quota."
		}
	}
	return append(out, volume)
}

// registryOurs: the namespace was made by a run.
func registryOurs(ns map[string]any) bool {
	return str(ns, "metadata", "labels", "app.kubernetes.io/managed-by") == ManagedBy
}

// registryInTheWay is what keeps a run from taking the registry on, "" when nothing does: the record comes before the first
// object, so a namespace or a class that is there without one is not this installation's, or its record was lost.
func registryInTheWay(ctx context.Context, wl *kamajik8s.Client) (string, error) {
	ns, err := wl.GetNamespace(ctx, FeatureRegistry)
	if err != nil {
		return "", err
	}
	class, err := wl.GetClusterScoped(ctx, "storage.k8s.io", "v1", "storageclasses", registryClass)
	if err != nil {
		return "", err
	}
	found := "Namespace " + FeatureRegistry
	switch {
	case registryOurs(ns):
		return "A run built a registry on the platform cluster, and the portal's database does not know it: it was restored from before that. Nothing was changed. " +
			"The images are there; do not delete namespace " + FeatureRegistry + ", their volume goes with it. Restore a newer backup of the database, or take spec.registry out for now.", nil
	case ns == nil && class == nil:
		return "", nil
	case ns == nil:
		found = "StorageClass " + registryClass
	}
	return found + " is on the platform cluster already and no run made it, so no run installs the registry: ArgoCD would overwrite what is there. " +
		"Move away what it holds, delete namespace " + FeatureRegistry + " and StorageClass " + registryClass + ", and start the apply again; or take spec.registry out.", nil
}

// registryVolume reports whether pv is the disk of the platform's registry: the volume that the chart's claim is bound to,
// in a namespace a run made. A claim of the operator's in a namespace of that name is none, nor is a disk left from a
// claim that is gone.
func (in *Installation) registryVolume(ctx context.Context, wl *kamajik8s.Client, pv map[string]any) (bool, error) {
	if in.Status.Registry == nil {
		if ns, err := wl.GetNamespace(ctx, FeatureRegistry); err != nil || !registryOurs(ns) {
			return false, err
		}
	}
	claim, err := wl.GetCore(ctx, "persistentvolumeclaims", FeatureRegistry, registryClaim)
	uid := str(claim, "metadata", "uid")
	return uid != "" && uid == str(pv, "spec", "claimRef", "uid") && str(claim, "spec", "volumeName") == str(pv, "metadata", "name"), err
}

// registryDNS compares what the portal's machine is told for the registry's name with its address. Never a failure: a
// site that forwards the registry from the internet may answer with its public address.
func (p Preflight) registryDNS(ctx context.Context, r *RegistrySpec) Check {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	const inside = " Clients inside, the nodes of customers' clusters and the sandbox machines among them, must get the inside address: the firewall of a sandbox machine opens that address alone."
	c := Check{ID: "registry-dns", Status: CheckOK, Message: r.Host + " is " + r.Address + " in DNS."}
	switch addrs, err := lookupHost(ctx, r.Host); {
	case err != nil:
		c.Status, c.Message = CheckWarn, r.Host+" is not in DNS as the portal's machine reads it ("+clip(err.Error())+"): make an A record for "+r.Address+"."+inside
	case !slices.Contains(addrs, r.Address):
		c.Status, c.Message = CheckWarn, "DNS answers the portal's machine "+strings.Join(addrs, ", ")+" for "+r.Host+", not the registry's address "+r.Address+"."+inside
	}
	return c
}

// registrySpace says whether the volume fits the boot storage of every system machine's node: a failure before it is
// built, with 15 % left free and with the volumes of the two stores that the same apply builds. After that, and beside it,
// a warning when the claims of the registry and of both stores, each at full size, are more than there is: on a thin
// storage they can promise it.
func (p Preflight) registrySpace(ctx context.Context, in *Installation, built bool) *Check {
	if p.CAPI == nil {
		return nil
	}
	c := &Check{ID: "registry-space", Status: CheckOK, Message: "Every system machine's node has room for the registry's volume."}
	storage := in.registryWanted().Storage
	need := int64(in.Spec.Registry.SizeGiB) << 30
	stores, _ := in.Spec.ObjectStore.storePairBytes()
	all := need + stores
	if in.Status.storeInventory().empty() {
		need = all
	}
	defs, err := p.CAPI.ListStorage(ctx)
	if err != nil {
		c.Status, c.Message = CheckWarn, "Could not read the site's storages, so whether the registry's volume fits is not known: "+err.Error()
		return c
	}
	i := slices.IndexFunc(defs, func(d pve.StorageDef) bool { return d.Storage == storage })
	var short, thin, unread []string
	for _, u := range rollUnits(in.Spec.platformCluster()) {
		if u.Group != GroupSystem || u.Machines == 0 {
			continue
		}
		rows, err := p.CAPI.NodeStorages(ctx, u.Node)
		row, ok := pve.NodeStorage{}, false
		if err == nil && i >= 0 {
			row, ok = storeNodeObservation(defs[i], rows)
		}
		switch {
		case !ok:
			unread = append(unread, u.Node)
		case !built && (row.Avail-need)*100 < row.Total*registryHeadroomPct:
			short = append(short, fmt.Sprintf("%s has %s free of %s", u.Node, gib(int(row.Avail>>20)), gib(int(row.Total>>20))))
		case all > row.Total:
			thin = append(thin, fmt.Sprintf("%s has %s in all", u.Node, gib(int(row.Total>>20))))
		}
	}
	switch {
	case len(short) > 0:
		c.Status = CheckFail
		c.Message = fmt.Sprintf("The storage %s has no room for %s of new volumes with %d %% left free: %s. Choose a smaller registry, or make room.", storage, gib(int(need>>20)), registryHeadroomPct, strings.Join(short, "; "))
	case len(unread) > 0:
		c.Status, c.Message = CheckWarn, "The storage "+storage+" could not be read on "+strings.Join(unread, ", ")+", so whether the registry's volume fits is not known."
	case len(thin) > 0:
		c.Status = CheckWarn
		c.Message = fmt.Sprintf("The volumes of the registry and of both object stores are %s at their full size, and %s: %s. When they fill up, the storage does before them, and everything on it stops.", gib(int(all>>20)), storage, strings.Join(thin, "; "))
	}
	return c
}

// ---- Remove ------------------------------------------------------------------------------------------

// ErrRegistryPreserved refuses a Remove that would delete the registry's images without the operator's approval.
var ErrRegistryPreserved = fmt.Errorf("the container registry was left as it is: a Remove deletes its disk with every image of every project. "+
	"Copy what is needed first, then start the Remove again with the approval (deleteData) %q", DeleteDataApproval)

// asksForDeleteData: a Remove deletes a recorded volume of this component only with the approval. Not isStoreComponent:
// switching object storage off deletes every volume of that list.
func asksForDeleteData(component string) bool {
	return component == FeatureRegistry || isStoreComponent(component)
}

// dataRefusal is storeRefusal with the registry's: why a run of kind may not start or go on without the approval, or nil.
func (in *Installation) dataRefusal(kind string, approved bool) error {
	err := in.storeRefusal(kind, approved)
	if kind == RunRemove && !approved && (in.Status.Registry != nil || in.registryMade()) {
		if err == nil {
			return ErrRegistryPreserved
		}
		return fmt.Errorf("%w. And %w", err, ErrRegistryPreserved)
	}
	return err
}

// dataRefusalCode is the code of a dataRefusal.
func dataRefusalCode(err error) string {
	if errors.Is(err, ErrObjectStorePreserved) {
		return CodeObjectStorePreserved
	}
	return CodeRegistryPreserved
}
