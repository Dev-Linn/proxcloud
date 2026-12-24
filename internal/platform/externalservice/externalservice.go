// Package externalservice backs the `externalService` table: each provider's connection
// (proxmox, ceph-s3, kamaji, dbaas) plus the encrypted `secret` (decrypted on read).
//
// config/secret are polymorphic free-form sub-documents, modeled as map[string]any with typed
// per-provider accessors over the known keys.
package externalservice

import (
	"context"
	"fmt"
	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/internal/cloud/powerdns"
	"github.com/mutex-solutions/proxcloud/internal/cloud/truenas"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ExternalServiceType values. Only CLOUD matters to the cloud slice.
const (
	TypeCloud   = "CLOUD"
	TypeCPanel  = "CPANEL"
	TypePayment = "PAYMENT"
)

// ExternalServiceStatus values.
const (
	StatusPublic   = "PUBLIC"
	StatusPrivate  = "PRIVATE"
	StatusDisabled = "DISABLED"
)

// ExternalService is a document in the "externalService" collection. `config` and `secret`
// are free-form sub-documents; `secret` is stored encrypted and is decrypted in-place by the
// Service on read (Service.decrypt → textcrypt.DecryptObject).
type ExternalService struct {
	ID               string         `json:"id,omitempty"`
	Name             string         `json:"name,omitempty"`
	DefaultPricePlan string         `json:"defaultPricePlan,omitempty"`
	Type             string         `json:"type,omitempty"`
	Status           string         `json:"status,omitempty"`
	Config           map[string]any `json:"config,omitempty"`
	// Secret is stored (encrypted at rest) and decrypted into memory on read. It is NEVER put on the
	// wire: this struct is not serialized to any response — admin reads go through a secret-stripped
	// path and cloud ops use it only in-memory.
	Secret any `json:"secret,omitempty"`
	// ObservationGeneration is derived from the stored encrypted credential before decrypt.
	// It is transient, never persisted or returned by provider APIs.
	ObservationGeneration string `json:"-"`
	// ProvisionError is the last failed attempt to provision a project on this provider, for the operator; a success
	// clears it. Set through Service.SetProvisionError only.
	ProvisionError *ProvisionError `json:"provisionError,omitempty"`
}

// ProvisionError says which project could not be provisioned on a provider, and why.
type ProvisionError struct {
	ProjectID string    `json:"projectId"`
	Message   string    `json:"message"`
	At        time.Time `json:"at"`
}

// IsDisabled / IsNotDisabled are the status helpers.
func (e *ExternalService) IsDisabled() bool    { return e.Status == StatusDisabled }
func (e *ExternalService) IsNotDisabled() bool { return !e.IsDisabled() }

// secretMap returns the decrypted secret as a map (nil if absent/not a map).
func (e *ExternalService) secretMap() map[string]any {
	m, _ := e.Secret.(map[string]any)
	return m
}

// Provider is config.provider; Shared is config.shared.
func (e *ExternalService) Provider() string { return str(e.Config["provider"]) }
func (e *ExternalService) Shared() bool     { return boolean(e.Config["shared"]) }

// AttachPolicyKey is the config key of the attach policy (AttachToNewProjects).
const AttachPolicyKey = "attachToNewProjects"

// AttachToNewProjects is config.attachToNewProjects: whether a project's first bootstrap provisions it onto this
// provider automatically. Absent means true, which is how every provider behaved before the setting existed. Off, a new
// project is not attached; an operator attaches it per project or with the bulk attach. It says nothing about projects
// already attached, and nothing about request routing.
func (e *ExternalService) AttachToNewProjects() bool {
	b, ok := e.Config[AttachPolicyKey].(bool)
	return !ok || b
}

// ValidateAttachPolicy refuses a config whose attachToNewProjects is set to anything but true or false. Absent (or
// null, which the caller drops) keeps the default.
func ValidateAttachPolicy(cfg map[string]any) error {
	v, ok := cfg[AttachPolicyKey]
	if !ok || v == nil {
		return nil
	}
	if _, isBool := v.(bool); !isBool {
		return fmt.Errorf("config.%s must be true or false", AttachPolicyKey)
	}
	return nil
}

// IsCephS3 reports whether this is a Ceph RGW (S3) object-store provider (config.provider == "ceph-s3").
// Object-store is the only service it serves, driven by the S3 + Admin Ops endpoints below.
func (e *ExternalService) IsCephS3() bool { return e.Provider() == "ceph-s3" }

// IsRustFS reports a RustFS object store (config.provider == "rustfs"), the Standard-tier S3 product. Same
// config keys as ceph-s3; adminApiUrl is the base URL the API reaches the admin paths on.
func (e *ExternalService) IsRustFS() bool { return e.Provider() == "rustfs" }

// IsTrueNAS reports a TrueNAS file-share provider (config.provider == "truenas"). Config: apiUrl, username,
// fingerprint/insecureTls, parentDataset, mountHost (default: the host of apiUrl), defaultQuotaGiB, region,
// snatSources (default: none, see ParseSNATSources); secret: apiKey.
func (e *ExternalService) IsTrueNAS() bool { return e.Provider() == "truenas" }

// IsPowerDNS reports a DNS zone provider (config.provider == "powerdns").
func (e *ExternalService) IsPowerDNS() bool { return e.Provider() == "powerdns" }

// PowerDNSService builds the zone service: config apiUrl, serverId, nameservers; secret apiKey.
func (e *ExternalService) PowerDNSService() (*powerdns.Service, error) {
	return powerdns.New(str(e.Config["apiUrl"]), str(e.Config["serverId"]), str(e.secretMap()["apiKey"]), strList(e.Config["nameservers"]))
}

// TrueNASService builds the share service. The caller closes its client.
// TrueNASMountHost is the address clients mount a share from: config.mountHost, or the API's host.
func (e *ExternalService) TrueNASMountHost() string {
	if host := str(e.Config["mountHost"]); host != "" {
		return host
	}
	if u, err := url.Parse(str(e.Config["apiUrl"])); err == nil {
		return u.Hostname()
	}
	return ""
}

func (e *ExternalService) TrueNASService() (*truenas.Service, error) {
	insecure, _ := e.Config["insecureTls"].(bool)
	c, err := truenas.New(truenas.Config{
		URL: str(e.Config["apiUrl"]), Username: str(e.Config["username"]), APIKey: str(e.secretMap()["apiKey"]),
		Fingerprint: str(e.Config["fingerprint"]), InsecureTLS: insecure,
	})
	if err != nil {
		return nil, err
	}
	parent := str(e.Config["parentDataset"])
	if parent == "" {
		return nil, fmt.Errorf("truenas: parentDataset is required")
	}
	host := e.TrueNASMountHost()
	snat, err := ParseSNATSources(e.Config["snatSources"])
	if err != nil {
		return nil, err
	}
	return &truenas.Service{C: c, Parent: parent, Host: host, SNATSources: snat}, nil
}

// ParseSNATSources reads config.snatSources in export form. Single hosts only: each entry goes on every export of the
// provider, so a range here would open every share to whole networks.
func ParseSNATSources(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("snatSources must be a list of addresses")
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, _ := it.(string)
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				return nil, fmt.Errorf("snatSources: %q is not an address", s)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if !p.IsSingleIP() || p.Addr().IsUnspecified() {
			return nil, fmt.Errorf("snatSources: %q is not a single host address", s)
		}
		out = append(out, p.String())
	}
	return out, nil
}

// IsObjectStore reports a provider that serves only buckets.
func (e *ExternalService) IsObjectStore() bool { return e.IsCephS3() || e.IsRustFS() }

// ObjectClient builds the object-store client for this provider, scoped to one project user. Empty project
// keys give an admin-only client.
func (e *ExternalService) ObjectClient(ctx context.Context, region, projectAccess, projectSecret, uid string) (*client.Client, error) {
	cfg := e.CephConfig(region, projectAccess, projectSecret, uid)
	if e.IsRustFS() {
		return client.NewRustFS(ctx, cfg)
	}
	return client.NewCephS3(ctx, cfg)
}

// S3Endpoint / AdminAPIURL are the ceph-s3 data + Admin Ops endpoints (config.s3Endpoint / config.adminApiUrl).
func (e *ExternalService) S3Endpoint() string  { return str(e.Config["s3Endpoint"]) }
func (e *ExternalService) AdminAPIURL() string { return str(e.Config["adminApiUrl"]) }

// S3WebsiteEndpoint is the RGW s3website endpoint (config.s3WebsiteEndpoint), i.e. the host behind
// rgw_dns_s3website_name. Buckets are served virtual-hosted at <bucket>.<thisHost>. Empty = the provider
// does not offer static website hosting.
func (e *ExternalService) S3WebsiteEndpoint() string { return str(e.Config["s3WebsiteEndpoint"]) }

// CephRegion is the provider region (the RGW zonegroup used for SigV4).
func (e *ExternalService) CephRegion() string { return e.providerRegion() }

// ValidateProviderRegion checks the resulting settings of a create or region edit.
func ValidateProviderRegion(region, regions any) error {
	names, _ := regions.(map[string]any)
	if len(names) > 1 && strings.TrimSpace(str(region)) == "" {
		return fmt.Errorf("config.region is required when config.regions names more than one region")
	}
	return nil
}

func (e *ExternalService) providerRegion() string {
	if r := str(e.Config["region"]); strings.TrimSpace(r) != "" {
		return r
	}
	names := e.RegionNames()
	if len(names) == 0 {
		return ""
	}
	gate := e.syncServiceSlug()
	services, _ := e.Config["services"].(map[string]any)
	for _, region := range names {
		for slug := range services {
			if (gate == "" || slug == gate) && e.ServiceEnabledInRegion(slug, region) {
				return region
			}
		}
	}
	return names[0]
}

// Match the regional switches in syncjob.Job.syncService and its provider handlers.
func (e *ExternalService) syncServiceSlug() string {
	switch {
	case e.IsProxmox():
		return "compute"
	case e.IsKamaji():
		return "kubernetes"
	case e.IsDbaas():
		return "database"
	case e.IsObjectStore():
		return "object-store"
	case e.IsTrueNAS():
		return "shares"
	case e.IsPowerDNS():
		return "dns"
	default:
		return "" // Sandbox has no regional sync gate; any enabled service counts.
	}
}

// DefaultRGWUIDPrefix is the per-project RGW user id prefix used when config.uidPrefix is absent.
const DefaultRGWUIDPrefix = "proxcloud-"

// UIDPrefix is the prefix on the per-project RGW user id: config.uidPrefix when the key is set (an
// explicit "" means no prefix, e.g. users already provisioned without one), else DefaultRGWUIDPrefix.
func (e *ExternalService) UIDPrefix() string {
	if v, ok := e.Config["uidPrefix"]; ok && v != nil {
		return str(v)
	}
	return DefaultRGWUIDPrefix
}

// DefaultQuotaGiB is the per-project storage quota to set at provision (config.defaultQuotaGiB; 0 = unset).
func (e *ExternalService) DefaultQuotaGiB() int {
	n, _ := intFrom(e.Config["defaultQuotaGiB"])
	return n
}

// RGWUIDFor is the canonical per-project RGW user id: config.uidPrefix + projectID. This is the ONE place
// it is derived — bootstrap persists this exact value on the binding + credential, and every ceph client
// scopes its admin-ops calls (user + bucket list) by it. Buckets live in RGW's DEFAULT tenant and are
// isolated by OWNERSHIP by this user, not by an RGW tenant.
func (e *ExternalService) RGWUIDFor(projectID string) string {
	return e.UIDPrefix() + projectID
}

// cephAdminKeys returns the decrypted RGW admin S3 keys (secret.adminAccessKey / secret.adminSecretKey).
func (e *ExternalService) cephAdminKeys() (access, secret string) {
	m := e.secretMap()
	return str(m["adminAccessKey"]), str(m["adminSecretKey"])
}

// CephConfig assembles the ceph-s3 connection config for client.NewCephS3. projectAccess/Secret are the
// per-project RGW user keys (empty → an admin-only client: list/stat/provision, no data I/O).
//
// rgwUID must ALREADY be the final user id — use RGWUIDFor(projectID) to derive it, or pass the value
// persisted on the credential/binding. The uidPrefix is NOT re-applied here, or a caller passing a stored
// (already-prefixed) uid would double-prefix it.
func (e *ExternalService) CephConfig(region, projectAccess, projectSecret, rgwUID string) client.ObjectStoreConfig {
	if region == "" {
		region = e.CephRegion()
	}
	adminAccess, adminSecret := e.cephAdminKeys()
	var quotaBytes int64
	if g := e.DefaultQuotaGiB(); g > 0 {
		quotaBytes = int64(g) * 1073741824
	}
	return client.ObjectStoreConfig{
		S3Endpoint:        e.S3Endpoint(),
		S3WebsiteEndpoint: e.S3WebsiteEndpoint(),
		AdminURL:          e.AdminAPIURL(),
		Region:            region,
		AdminAccessKey:    adminAccess,
		AdminSecretKey:    adminSecret,
		ProjectAccessKey:  projectAccess,
		ProjectSecretKey:  projectSecret,
		RGWUID:            rgwUID,
		DefaultQuotaBytes: quotaBytes,
		CABundle:          str(e.Config["caCert"]),
	}
}

// Metrics-source values (config.metrics.source). Absent/blank = none: the metrics job skips
// the provider's servers silently instead of failing per-server per-hour against a
// telemetry-less cloud.
const (
	MetricsSourcePrometheus = "prometheus"
	MetricsSourceNone       = "none"
	// MetricsSourcePVE is the Proxmox default: public-NIC counters off status/current.
	MetricsSourcePVE = "pve"
)

// metricsConfig returns the config.metrics sub-map (nil-safe).
func (e *ExternalService) metricsConfig() map[string]any {
	m, _ := e.Config["metrics"].(map[string]any)
	return m
}

// MetricsSource returns config.metrics.source, defaulting to the native counters on a proxmox
// provider and to none on every other.
func (e *ExternalService) MetricsSource() string {
	if s := str(e.metricsConfig()["source"]); s != "" {
		return s
	}
	if e.IsProxmox() {
		return MetricsSourcePVE
	}
	return MetricsSourceNone
}

// PrometheusMetricsConfig assembles the Prometheus usage-source config from
// config.metrics.prometheus.* plus the DECRYPTED credential leaves
// (secret.prometheusBasicPassword / secret.prometheusBearerToken — encrypted at rest and
// stripped from admin reads like every other secret field; the basic-auth USERNAME is not a
// secret and lives in config).
func (e *ExternalService) PrometheusMetricsConfig() metrics.PrometheusConfig {
	p, _ := e.metricsConfig()["prometheus"].(map[string]any)
	headers := map[string]string{}
	if hs, ok := p["headers"].(map[string]any); ok {
		for k, v := range hs {
			if s := str(v); k != "" && s != "" {
				headers[k] = s
			}
		}
	}
	timeout, _ := intFrom(p["timeoutSeconds"])
	secret := e.secretMap()
	return metrics.PrometheusConfig{
		URL:            str(p["url"]),
		Schema:         str(p["schema"]),
		Headers:        headers,
		BasicUser:      str(p["basicUser"]),
		BasicPassword:  str(secret["prometheusBasicPassword"]),
		BearerToken:    str(secret["prometheusBearerToken"]),
		InsecureTLS:    boolean(p["insecureTls"]),
		CACert:         str(p["caCert"]),
		TimeoutSeconds: timeout,
	}
}

// RegionNames returns the keys of config.regions in name order.
func (e *ExternalService) RegionNames() []string {
	regions, ok := e.Config["regions"].(map[string]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(regions))
	for k := range regions {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ServiceEnabledInRegion reports whether config.services[slug][region] is toggled on —
// the same admin Services-tab map the client menu gates on. A provider with NO services
// map at all says yes to everything (legacy docs predate the map; sync everything rather
// than nothing).
func (e *ExternalService) ServiceEnabledInRegion(slug, region string) bool {
	svcs, ok := e.Config["services"].(map[string]any)
	if !ok || len(svcs) == 0 {
		return true
	}
	regions, _ := svcs[slug].(map[string]any)
	b, _ := regions[region].(bool)
	return b
}

// ObjectStoreEnabled reports whether the Services tab leaves this object store on in any region of the row. config.region
// is the region S3 requests are signed with; the switch sits under the site's region key, which can be another one: a
// managed-services run registers its store with region "us-east-1" and the switch under the Proxmox provider's key. Such
// a store is off while the provider is DISABLED; one whose switch is under the signing region is read then too, as the
// other providers are.
func (e *ExternalService) ObjectStoreEnabled() bool {
	return e.ServiceEnabledInRegion("object-store", e.CephRegion()) ||
		e.IsNotDisabled() && slices.ContainsFunc(e.RegionNames(), func(region string) bool {
			return e.ServiceEnabledInRegion("object-store", region)
		})
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func boolean(v any) bool {
	b, _ := v.(bool)
	return b
}

func intFrom(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}
