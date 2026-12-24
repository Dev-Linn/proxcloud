// Package config loads ProxCloud runtime configuration in a way that is
// wire-compatible with the deployment contract: a mounted application.yml
// overlaid with a small set of injected environment variables.
//
// The Helm chart (deploy/charts/proxcloud) mounts application.yml at
// /opt/proxcloud/api/application.yml and injects PROXCLOUD_DB_URL,
// PROXCLOUD_RABBITMQ_USERNAME/PASSWORD and PROXCLOUD_ENCRYPTION_DEFAULT_KEY as env
// vars. We reproduce exactly that merge so the chart values/secrets work
// unchanged.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/billingprovider"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// DefaultConfigPath is where the chart mounts application.yml.
const DefaultConfigPath = "/opt/proxcloud/api/application.yml"

type OAuth2Realm struct {
	IssuerURI string
	ClientID  string
	// DiscoveryURI is where THIS process fetches the OIDC metadata + JWKS when that
	// differs from the issuer the browser (and therefore the token's `iss`) uses —
	// split-horizon DNS, a reverse proxy, or a container network where the IdP is
	// reachable under an internal name. Empty = fetch from IssuerURI (the default).
	// The issuer in the token is still enforced against IssuerURI.
	DiscoveryURI string
}

type Config struct {
	Server struct {
		Port int
		// MaxBodyBytes caps a request body on every route that does not set its own cap (uploads do). 0 = no cap.
		MaxBodyBytes int64
		// WriteRatePerMinute and WriteBurst bound the mutating requests (POST, PUT, PATCH, DELETE) of one principal
		// on one replica: a token bucket of WriteBurst that refills at WriteRatePerMinute. 0 = no limit.
		WriteRatePerMinute int
		WriteBurst         int
		// ShutdownDelay is how long the pod stays up, already not ready, before it stops taking connections: the
		// time the endpoint removal needs to reach every proxy.
		ShutdownDelay time.Duration
		// ShutdownGrace bounds the whole drain that follows: requests that are running and running scheduled jobs. A
		// server create is not one of them (it builds in a durable job, which the next process resumes), but a
		// rebuild, an image made from a server and a load balancer create still run inside their request for minutes.
		ShutdownGrace time.Duration
	}
	Management struct {
		Port int
	}
	DB struct {
		URL string // PostgreSQL DSN (writable PRIMARY; all correctness paths)
		// Pool bounds of the primary pool. MaxConns 0 keeps a max_conns of the DSN, else the default below.
		MaxConns        int
		MaxConnIdleTime time.Duration
		MaxConnLifetime time.Duration
		// ReadURL is optional, read-only, lag-tolerant job HISTORY/metrics only.
		// Empty means primary fallback; it is never passed to repos or workers.
		ReadURL string
	}
	Rabbit struct {
		Host     string
		Port     int
		Username string
		Password string
	}
	Encryption struct {
		DefaultKey string
	}
	Mail struct {
		// ReminderOutboxEnabled opts into atomic savings-reminder ENQUEUE only.
		// It never starts a dispatcher or sends SMTP. Default false keeps legacy behavior.
		ReminderOutboxEnabled bool
		// ProjectInviteOutboxEnabled opts only NEW project invites into atomic
		// enqueue. Cancellation of persisted durable invites is always wired.
		ProjectInviteOutboxEnabled bool
		// ValidationApprovedOutboxEnabled opts only new approval transitions into
		// atomic mail decisions; never starts delivery or activation retries.
		ValidationApprovedOutboxEnabled bool
		// SavingsExpiredOutboxEnabled selects one fixed notice per canonical
		// expired term, never delivery. Default OFF; cancellation stays wired.
		SavingsExpiredOutboxEnabled bool
	}
	Self struct {
		BaseURL      string
		APIBaseURL   string
		UIBaseURL    string
		AdminBaseURL string
	}
	Auth struct {
		Main     OAuth2Realm
		Admin    OAuth2Realm
		AdminAPI OAuth2Realm
		// AllowSharedRealm (PROXCLOUD_AUTH_ALLOW_SHARED_REALM) lets the operator realms be the
		// customer realm. Development only: see Validate.
		AllowSharedRealm bool
		// MCPRequireAudience (PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE) refuses a customer's sign-in token on /mcp
		// whose audience is not proxcloud-mcp. Off, such a token's client is logged.
		MCPRequireAudience bool
	}
	// SSO is per-organization single sign-on. An empty ClientSecret leaves the feature off: it needs
	// a Keycloak service account in the customer realm to create identity providers.
	SSO struct {
		ClientID        string
		ClientSecret    string
		ReservedDomains []string // never claimable by an organization
		AllowInternal   bool     // development only: IdPs on http and on private addresses
		ManageMail      bool     // the customer realm is in the Keycloak ProxCloud installs: give it the portal's mail server
	}
	// DefaultRegion is the region assumed when a provider doc names none
	// (PROXCLOUD_DEFAULT_REGION / proxcloud.default-region, default "default").
	DefaultRegion string
	// Jobs gates the in-process scheduled jobs (charge cron + cloud metrics ingestion).
	// OFF by default: a plain deploy stays dormant until the gated live rating run flips
	// PROXCLOUD_JOBS_SCHEDULER_ENABLED=true (so deploys never charge bills unexpectedly).
	Jobs struct {
		SchedulerEnabled bool // auto-start the charge/metrics crons (charges bills on a timer)
		// MaintenanceOff stops the maintenance jobs (PROXCLOUD_JOBS_MAINTENANCE_ENABLED=false): the portal's own
		// upkeep, which charges nothing and runs with the scheduler off too. For a look at a restored database.
		MaintenanceOff bool
		// DebugTriggers exposes the on-demand mgmt triggers (POST /debug/run-{sync,metrics,charge},
		// gen-hmac-key, ...) WITHOUT auto-starting the crons. They have no authentication, so this
		// flag alone mounts them (SchedulerEnabled does not) and belongs on development and lab
		// installs only.
		DebugTriggers bool
		// RabbitFanout is a rejected legacy migration flag, not a live code path.
		RabbitFanout      bool
		WorkerConcurrency int
		PollInterval      time.Duration
		LeaseDuration     time.Duration
		// SyncProjectTimeout bounds one project's pass in the services sync, so one project whose provider hangs
		// cannot use up the run's time for all the projects after it.
		SyncProjectTimeout time.Duration
		// TemplateUpdatesVM turns on the VM template update executor (docs/template-updates.md):
		// admins may enqueue imports of published GHCR VM artifacts as new Proxmox templates and
		// a fenced runner executes them. OFF by default until lab-verified.
		TemplateUpdatesVM bool
		// TemplateUpdatesSandbox turns on the built-in sandbox image mirror (docs/template-updates.md §5): the
		// fenced runner AND the mirror/rollback endpoints. OFF by default until verified on a real cluster.
		TemplateUpdatesSandbox bool
		// TemplateUpdatesCatalogMode is the signed VM catalog reader mode (docs/template-updates.md):
		// "follow" (default, track the v1 pointer), "pinned" (read exactly TemplateUpdatesCatalogDigest) or
		// "off" (no catalog request at all; the built-in list). Read at start; shown on the page.
		TemplateUpdatesCatalogMode string
		// TemplateUpdatesCatalogDigest is the sha256:<64hex> manifest the "pinned" mode reads and never the
		// pointer. Required for "pinned", refused in the other modes.
		TemplateUpdatesCatalogDigest string
		// TemplateUpdatesCatalogRegistry is a mirror host (host[:port], no scheme/path/credentials) serving the
		// same catalog repository path; the catalog and bundle fetches go to it instead of ghcr.io. "" = ghcr.io.
		TemplateUpdatesCatalogRegistry string
		// PlatformEnabled turns on the managed-services platform's installation routes (docs/adr/0009): its records,
		// credentials, preflight, plan and runs. Its runner starts only with TemplateUpdatesVM on too. OFF by default until
		// the in-platform path has run on a lab.
		PlatformEnabled bool
		// PlatformSkipRolloutGate turns off the check an upgrade run of the platform makes before the cluster chart of
		// the target BOM syncs (platformlife.Runner.SkipRolloutGate). OFF by default: the check runs.
		PlatformSkipRolloutGate bool
	}
	// Billing selects which engine charges bills, and — when that is an external service — how to
	// reach it.
	Billing struct {
		// Provider is "native" (default) or "external".
		//
		// native   charges bills with the billing engine in this repository. It needs nothing but
		//          PostgreSQL, and it is what a plain checkout of proxcloud runs: a complete billing
		//          system out of the box.
		// external delegates rating to a separate billing service. ProxCloud still resolves what to
		//          bill — it owns the cloud resource cache — and POSTs the resolved resources
		//          to URL. Requires URL and Token.
		//
		// Only the charge step changes. Every other billing surface behaves identically.
		Provider string
		// URL is the external billing service (in-cluster, e.g.
		// http://cloud-billing.billing.svc.cluster.local:8080). Ignored by the native provider.
		URL string
		// Timeout bounds one billing call. A charge carries every billable resource for a profile,
		// so it is deliberately generous compared to an interactive request.
		Timeout time.Duration
		// Token is the shared bearer token for the billing service's internal API. It must match
		// that service's CLOUD_INTERNAL_TOKEN; without it the charge calls get a 401.
		Token string
		// CallbackToken is the shared secret the billing service presents when calling back to
		// suspend/resume clouds, activate projects or send mail. Empty → those callbacks are not
		// mounted at all. They can pause a customer's whole fleet, so they are never exposed
		// unauthenticated, network policy notwithstanding.
		CallbackToken string
	}
	// CSIGateway is the listener proxmox-csi controllers of tenant clusters call instead of PVE (internal/cloud/csigw).
	// Empty Addr: not served. TLS only, so a cert and key are required with an address.
	CSIGateway struct {
		Addr    string
		TLSCert string
		TLSKey  string
		// URL is the gateway as the services cluster's controllers reach it (https://host:port), CAFile the PEM they
		// trust its certificate with. Set, new clusters run their proxmox-csi controller there; empty, they keep the
		// tenant-side one. Independent of Addr: the replica that creates a cluster need not serve the gateway.
		URL    string
		CAFile string
		// SelfSigned makes the API create an ECDSA key and a self-signed certificate for the URL's host in TLSKey and
		// TLSCert when they do not exist, and trust it as the CA (CAFile defaults to TLSCert). For a site with no
		// certificate of its own, such as Docker Compose (proxcloud-up.sh --cluster-gateway).
		SelfSigned bool
		// LBControllerImage is the portal's own image (proxcloud-api, which carries cmd/lb-controller) that the load
		// balancer controllers of managed clusters run. Set at a cluster's create, at "Enable load balancer controller"
		// and at its chart bump, never re-pinned by the sync. Empty: no cluster gets a controller.
		LBControllerImage string
	}
	// UpdateCheck is the daily question for the newest version (internal/updatecheck, docs/update-check.md). From the
	// environment only.
	UpdateCheck struct {
		// Mode (PROXCLOUD_UPDATE_CHECK) is "on" (default), "log" (print the request, send nothing) or "off". A value
		// that is not known is "off", and so is a DO_NOT_TRACK that is set.
		Mode string
		// Method (PROXCLOUD_INSTALL_METHOD, set by the chart and the Compose file) is "compose", "helm" or "unknown".
		Method string
	}
	LogLevel string
}

// Load reads application.yml (if present) and overlays the env vars the chart
// injects. Env always wins over the file.
func Load() (*Config, error) {
	k := koanf.New(".")

	path := envOr("PROXCLOUD_CONFIG_FILE", DefaultConfigPath)
	if _, err := os.Stat(path); err == nil {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("load %s: %w", path, err)
		}
	}

	c := &Config{}

	// Ports (yaml: server.port / management.server.port).
	c.Server.Port = intOr(k.Int("server.port"), 8080)
	c.Management.Port = intOr(k.Int("management.server.port"), 8081)

	// PostgreSQL — the primary datastore; injected purely via env by the chart.
	c.DB.URL = envOr("PROXCLOUD_DB_URL", k.String("db.url"))
	c.DB.ReadURL = envOr("PROXCLOUD_DB_READ_URL", k.String("db.read-url"))

	// RabbitMQ — host/port from yaml, creds from env.
	c.Rabbit.Host = envOr("PROXCLOUD_RABBITMQ_HOST", k.String("rabbitmq.host"))
	c.Rabbit.Port = intOr(envInt("PROXCLOUD_RABBITMQ_PORT"), intOr(k.Int("rabbitmq.port"), 5672))
	c.Rabbit.Username = envOr("PROXCLOUD_RABBITMQ_USERNAME", k.String("rabbitmq.username"))
	c.Rabbit.Password = envOr("PROXCLOUD_RABBITMQ_PASSWORD", k.String("rabbitmq.password"))

	// Data-at-rest key (env). The config binds proxcloud.encryption.default.key (config
	// prefix "proxcloud.encryption.default", field "key") — read that path too, then the
	// dashed alias, so the key resolves from the same chart value either way.
	c.Encryption.DefaultKey = envOr("PROXCLOUD_ENCRYPTION_DEFAULT_KEY",
		firstNonEmpty(k.String("proxcloud.encryption.default.key"), k.String("proxcloud.encryption.default-key")))

	if raw := os.Getenv("PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED boolean")
		}
		c.Mail.ReminderOutboxEnabled = value
	}

	if raw := os.Getenv("PROXCLOUD_MAIL_PROJECT_INVITE_OUTBOX_ENABLED"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid PROXCLOUD_MAIL_PROJECT_INVITE_OUTBOX_ENABLED boolean")
		}
		c.Mail.ProjectInviteOutboxEnabled = value
	}

	if raw := os.Getenv("PROXCLOUD_MAIL_VALIDATION_APPROVED_OUTBOX_ENABLED"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid PROXCLOUD_MAIL_VALIDATION_APPROVED_OUTBOX_ENABLED boolean")
		}
		c.Mail.ValidationApprovedOutboxEnabled = value
	}

	if raw := os.Getenv("PROXCLOUD_MAIL_SAVINGS_EXPIRED_OUTBOX_ENABLED"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid PROXCLOUD_MAIL_SAVINGS_EXPIRED_OUTBOX_ENABLED boolean")
		}
		c.Mail.SavingsExpiredOutboxEnabled = value
	}

	// Per-organization SSO.
	c.SSO.ClientID = envOr("PROXCLOUD_SSO_KC_CLIENT_ID", "proxcloud-idp-admin")
	c.SSO.ClientSecret = os.Getenv("PROXCLOUD_SSO_KC_CLIENT_SECRET")
	c.SSO.ReservedDomains = strings.Split(os.Getenv("PROXCLOUD_SSO_RESERVED_DOMAINS"), ",")
	c.SSO.AllowInternal = os.Getenv("PROXCLOUD_SSO_ALLOW_INTERNAL_IDP") == "true"
	c.SSO.ManageMail = os.Getenv("PROXCLOUD_SSO_KC_MANAGE_MAIL") == "true"

	// Self URLs.
	c.Self.BaseURL = envOr("PROXCLOUD_SELF_BASE_URL", k.String("proxcloud.self.base-url"))
	c.Self.APIBaseURL = envOr("PROXCLOUD_SELF_API_BASE_URL", k.String("proxcloud.self.api-base-url"))
	c.Self.UIBaseURL = envOr("PROXCLOUD_SELF_UI_BASE_URL", k.String("proxcloud.self.ui-base-url"))
	c.Self.AdminBaseURL = envOr("PROXCLOUD_SELF_ADMIN_BASE_URL", k.String("proxcloud.self.admin-base-url"))

	// Auth realms (yaml; issuer-uri may be empty when a realm uses LOCAL_IDP).
	// Env overrides let the test point Go at the in-cluster Keycloak service
	// URL so the token's `iss` (Host-derived) matches what the pod resolves.
	c.Auth.Main = realmEnv(k, "auth.main.oauth2", "AUTH_MAIN_OAUTH2")
	c.Auth.Admin = realmEnv(k, "auth.admin.oauth2", "AUTH_ADMIN_OAUTH2")
	c.Auth.AdminAPI = realmEnv(k, "auth.admin-api.oauth2", "AUTH_ADMIN_API_OAUTH2")
	c.Auth.AllowSharedRealm = boolEnv("PROXCLOUD_AUTH_ALLOW_SHARED_REALM") || k.Bool("auth.allow-shared-realm")
	c.Auth.MCPRequireAudience = boolEnv("PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE") || k.Bool("auth.mcp-require-audience")

	c.DefaultRegion = firstNonEmpty(envOr("PROXCLOUD_DEFAULT_REGION", k.String("proxcloud.default-region")), "default")

	// Scheduled jobs (charge cron + cloud metrics) — OFF unless explicitly enabled.
	c.Jobs.SchedulerEnabled = boolEnv("PROXCLOUD_JOBS_SCHEDULER_ENABLED") || k.Bool("proxcloud.jobs.scheduler-enabled")
	switch v := strings.ToLower(envOr("PROXCLOUD_JOBS_MAINTENANCE_ENABLED", k.String("proxcloud.jobs.maintenance-enabled"))); v {
	case "", "true":
	case "false":
		c.Jobs.MaintenanceOff = true
	default: // a misspelt switch must not start what somebody meant to stop
		return nil, fmt.Errorf("invalid PROXCLOUD_JOBS_MAINTENANCE_ENABLED: use true or false")
	}
	c.Jobs.DebugTriggers = boolEnv("PROXCLOUD_JOBS_DEBUG_TRIGGERS") || k.Bool("proxcloud.jobs.debug-triggers")
	c.Jobs.RabbitFanout = boolEnv("PROXCLOUD_JOBS_RABBIT_FANOUT") || k.Bool("proxcloud.jobs.rabbit-fanout")
	c.Jobs.TemplateUpdatesVM = boolEnv("PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED") || k.Bool("proxcloud.template-updates.vm-enabled")
	c.Jobs.TemplateUpdatesSandbox = boolEnv("PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED") || k.Bool("proxcloud.template-updates.sandbox-enabled")
	c.Jobs.TemplateUpdatesCatalogMode = envOr("PROXCLOUD_TEMPLATE_UPDATES_CATALOG", "follow")
	c.Jobs.TemplateUpdatesCatalogDigest = os.Getenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST")
	c.Jobs.TemplateUpdatesCatalogRegistry = os.Getenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY")
	c.Jobs.PlatformEnabled = boolEnv("PROXCLOUD_PLATFORM_ENABLED") || k.Bool("proxcloud.platform.enabled")
	c.Jobs.PlatformSkipRolloutGate = boolEnv("PROXCLOUD_PLATFORM_SKIP_ROLLOUT_GATE")
	c.Jobs.WorkerConcurrency = 2
	if raw := os.Getenv("PROXCLOUD_JOBS_WORKER_CONCURRENCY"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid PROXCLOUD_JOBS_WORKER_CONCURRENCY integer")
		}
		c.Jobs.WorkerConcurrency = value
	}
	c.Jobs.PollInterval = time.Second
	c.Jobs.LeaseDuration = time.Minute
	c.Jobs.SyncProjectTimeout = 5 * time.Minute
	// The HTTP server's limits and its shutdown, and the primary pool's bounds (docs/configuration.md).
	c.Server.MaxBodyBytes, c.Server.WriteRatePerMinute, c.Server.WriteBurst = 1<<20, 600, 300
	c.Server.ShutdownDelay, c.Server.ShutdownGrace = 5*time.Second, 16*time.Minute
	c.DB.MaxConns, c.DB.MaxConnIdleTime, c.DB.MaxConnLifetime = 0, 5*time.Minute, time.Hour
	for key, target := range map[string]*int64{"PROXCLOUD_SERVER_MAX_BODY_BYTES": &c.Server.MaxBodyBytes} {
		if raw := os.Getenv(key); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 0 {
				return nil, fmt.Errorf("invalid %s: a non-negative integer is required", key)
			}
			*target = value
		}
	}
	for key, target := range map[string]*int{"PROXCLOUD_SERVER_WRITE_RATE_PER_MINUTE": &c.Server.WriteRatePerMinute, "PROXCLOUD_SERVER_WRITE_BURST": &c.Server.WriteBurst, "PROXCLOUD_DB_MAX_CONNS": &c.DB.MaxConns} {
		if raw := os.Getenv(key); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 0 {
				return nil, fmt.Errorf("invalid %s: a non-negative integer is required", key)
			}
			*target = value
		}
	}
	for key, target := range map[string]*time.Duration{
		"PROXCLOUD_JOBS_POLL_INTERVAL": &c.Jobs.PollInterval, "PROXCLOUD_JOBS_LEASE_DURATION": &c.Jobs.LeaseDuration,
		"PROXCLOUD_JOBS_SYNC_PROJECT_TIMEOUT": &c.Jobs.SyncProjectTimeout,
		"PROXCLOUD_SERVER_SHUTDOWN_DELAY":     &c.Server.ShutdownDelay, "PROXCLOUD_SERVER_SHUTDOWN_GRACE": &c.Server.ShutdownGrace,
		"PROXCLOUD_DB_MAX_CONN_IDLE_TIME": &c.DB.MaxConnIdleTime, "PROXCLOUD_DB_MAX_CONN_LIFETIME": &c.DB.MaxConnLifetime,
	} {
		if raw := os.Getenv(key); raw != "" {
			value, err := time.ParseDuration(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid %s duration", key)
			}
			*target = value
		}
	}
	// Billing provider. Unset → native, so an existing deployment keeps charging exactly as before.
	c.Billing.Provider = billingprovider.Normalize(
		envOr("PROXCLOUD_BILLING_PROVIDER", k.String("proxcloud.billing.provider")))

	c.Billing.URL = firstNonEmpty(os.Getenv("PROXCLOUD_BILLING_URL"), k.String("proxcloud.billing.url"))
	c.Billing.Timeout = 60 * time.Second
	if s := os.Getenv("PROXCLOUD_BILLING_TIMEOUT"); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			c.Billing.Timeout = d
		}
	}
	c.Billing.Token = envOr("PROXCLOUD_BILLING_TOKEN", k.String("proxcloud.billing.token"))
	c.Billing.CallbackToken = envOr("PROXCLOUD_BILLING_CALLBACK_TOKEN", k.String("proxcloud.billing.callback-token"))

	c.CSIGateway.Addr = envOr("PROXCLOUD_CSI_GATEWAY_ADDR", k.String("proxcloud.csi-gateway.addr"))
	c.CSIGateway.TLSCert = envOr("PROXCLOUD_CSI_GATEWAY_TLS_CERT", k.String("proxcloud.csi-gateway.tls-cert"))
	c.CSIGateway.TLSKey = envOr("PROXCLOUD_CSI_GATEWAY_TLS_KEY", k.String("proxcloud.csi-gateway.tls-key"))
	c.CSIGateway.URL = envOr("PROXCLOUD_CSI_GATEWAY_URL", k.String("proxcloud.csi-gateway.url"))
	c.CSIGateway.CAFile = envOr("PROXCLOUD_CSI_GATEWAY_CA_FILE", k.String("proxcloud.csi-gateway.ca-file"))
	c.CSIGateway.SelfSigned = boolEnv("PROXCLOUD_CSI_GATEWAY_SELF_SIGNED") || k.Bool("proxcloud.csi-gateway.self-signed")
	c.CSIGateway.LBControllerImage = envOr("PROXCLOUD_LB_CONTROLLER_IMAGE", k.String("proxcloud.csi-gateway.lb-controller-image"))
	if c.CSIGateway.SelfSigned && c.CSIGateway.CAFile == "" {
		c.CSIGateway.CAFile = c.CSIGateway.TLSCert
	}

	c.UpdateCheck.Mode = updateCheckMode(os.Getenv("PROXCLOUD_UPDATE_CHECK"), os.Getenv("DO_NOT_TRACK"))
	c.UpdateCheck.Method = "unknown"
	if m := os.Getenv("PROXCLOUD_INSTALL_METHOD"); m == "compose" || m == "helm" {
		c.UpdateCheck.Method = m
	}

	c.LogLevel = strings.ToUpper(firstNonEmpty(k.String("logging.level.root"), "INFO"))

	return c, nil
}

// Validate fails fast on missing required config — follows the fail-closed
// bootstrap principle (a half-configured service must not serve traffic).
func (c *Config) Validate() error {
	// An operator is whoever holds a token of the operator realm (auth.admin, auth.admin-api); the
	// client id in the token narrows that only as far as the realm restricts who may use the client,
	// and a customer realm with open sign-up restricts nobody. So with the customer realm as an
	// operator realm, every customer who signs up is a SUPER_ADMIN one login away. Refuse to start
	// like that unless the development switch says it is meant.
	if c.SharedRealm() && !c.Auth.AllowSharedRealm {
		return fmt.Errorf("the customer realm (AUTH_MAIN_OAUTH2_ISSUER_URI) is also an operator realm (AUTH_ADMIN_OAUTH2_ISSUER_URI / " +
			"AUTH_ADMIN_API_OAUTH2_ISSUER_URI): every customer account could then act as an operator. Give operators a realm of their own. " +
			"On a development machine only, PROXCLOUD_AUTH_ALLOW_SHARED_REALM=true starts anyway; see docs/auth.md")
	}
	var missing []string
	if c.DB.URL == "" {
		missing = append(missing, "PROXCLOUD_DB_URL")
	}
	if c.Jobs.RabbitFanout {
		return fmt.Errorf("PROXCLOUD_JOBS_RABBIT_FANOUT / proxcloud.jobs.rabbit-fanout was removed: stop old producers, drain/reconcile proxcloud.charge, then clear the flag; see docs/durable-jobs.md")
	}
	if c.Jobs.WorkerConcurrency < 1 || c.Jobs.WorkerConcurrency > 16 || c.Jobs.PollInterval < 100*time.Millisecond || c.Jobs.PollInterval > time.Minute || c.Jobs.LeaseDuration < 10*time.Second || c.Jobs.LeaseDuration > 10*time.Minute {
		return fmt.Errorf("invalid durable job settings: concurrency must be 1..16, poll 100ms..1m, lease 10s..10m")
	}
	if c.Server.ShutdownDelay < 0 || c.Server.ShutdownDelay > 5*time.Minute || c.Server.ShutdownGrace < 0 || c.Server.ShutdownGrace > 2*time.Hour {
		return fmt.Errorf("invalid shutdown settings: PROXCLOUD_SERVER_SHUTDOWN_DELAY must be 0..5m and PROXCLOUD_SERVER_SHUTDOWN_GRACE 0..2h")
	}
	if c.Jobs.SyncProjectTimeout < 0 || c.DB.MaxConnIdleTime < 0 || c.DB.MaxConnLifetime < 0 {
		return fmt.Errorf("invalid duration: PROXCLOUD_JOBS_SYNC_PROJECT_TIMEOUT, PROXCLOUD_DB_MAX_CONN_IDLE_TIME and PROXCLOUD_DB_MAX_CONN_LIFETIME must not be negative")
	}
	if c.Mail.ReminderOutboxEnabled && len(c.Encryption.DefaultKey) < 32 {
		return fmt.Errorf("durable reminders require a >=32-byte PROXCLOUD_ENCRYPTION_DEFAULT_KEY; enqueue only, dispatch remains disabled")
	}
	if c.Mail.ProjectInviteOutboxEnabled && len(c.Encryption.DefaultKey) < 32 {
		return fmt.Errorf("durable project invites require a >=32-byte PROXCLOUD_ENCRYPTION_DEFAULT_KEY; enqueue only, dispatch remains disabled")
	}
	if c.Mail.ValidationApprovedOutboxEnabled && len(c.Encryption.DefaultKey) < 32 {
		return fmt.Errorf("durable validation approvals require a >=32-byte PROXCLOUD_ENCRYPTION_DEFAULT_KEY; enqueue only, dispatch remains disabled")
	}
	if c.Mail.SavingsExpiredOutboxEnabled && len(c.Encryption.DefaultKey) < 32 {
		return fmt.Errorf("durable savings expired notices require a >=32-byte PROXCLOUD_ENCRYPTION_DEFAULT_KEY; enqueue only, dispatch remains disabled")
	}
	// Remote charging without a billing URL would silently stop charging bills altogether — the
	// cron would fire, find nowhere to send the work, and log. Fail closed instead.
	// An unknown provider name is a typo, and silently defaulting one would charge bills with an
	// engine the operator did not choose.
	if err := billingprovider.Validate(c.Billing.Provider); err != nil {
		return fmt.Errorf("invalid billing configuration: %w", err)
	}
	// The external provider cannot work without somewhere to send the charge, and a cron that
	// fires, finds nowhere to send it and logs is a silent billing outage.
	if c.Billing.Provider == billingprovider.External {
		if c.Billing.URL == "" {
			missing = append(missing, `PROXCLOUD_BILLING_URL (required when PROXCLOUD_BILLING_PROVIDER=external)`)
		}
		if c.Billing.Token == "" {
			missing = append(missing, `PROXCLOUD_BILLING_TOKEN (required when PROXCLOUD_BILLING_PROVIDER=external)`)
		}
	}
	if c.CSIGateway.Addr != "" && (c.CSIGateway.TLSCert == "" || c.CSIGateway.TLSKey == "") {
		missing = append(missing, "PROXCLOUD_CSI_GATEWAY_TLS_CERT and PROXCLOUD_CSI_GATEWAY_TLS_KEY (required with PROXCLOUD_CSI_GATEWAY_ADDR)")
	}
	if c.CSIGateway.SelfSigned && (c.CSIGateway.URL == "" || c.CSIGateway.TLSCert == "" || c.CSIGateway.TLSKey == "") {
		missing = append(missing, "PROXCLOUD_CSI_GATEWAY_URL, PROXCLOUD_CSI_GATEWAY_TLS_CERT and PROXCLOUD_CSI_GATEWAY_TLS_KEY (required with PROXCLOUD_CSI_GATEWAY_SELF_SIGNED)")
	}
	if c.CSIGateway.URL != "" && (c.CSIGateway.CAFile == "" || !strings.HasPrefix(c.CSIGateway.URL, "https://")) {
		missing = append(missing, "PROXCLOUD_CSI_GATEWAY_CA_FILE and an https:// PROXCLOUD_CSI_GATEWAY_URL (required together)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required config: %s", strings.Join(missing, ", "))
	}
	return nil
}

func realmEnv(k *koanf.Koanf, yamlPrefix, envPrefix string) OAuth2Realm {
	return OAuth2Realm{
		IssuerURI:    envOr(envPrefix+"_ISSUER_URI", k.String(yamlPrefix+".issuer-uri")),
		ClientID:     envOr(envPrefix+"_CLIENT_ID", k.String(yamlPrefix+".client-id")),
		DiscoveryURI: envOr(envPrefix+"_DISCOVERY_URI", k.String(yamlPrefix+".discovery-uri")),
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string) int {
	v := os.Getenv(key)
	if v == "" {
		return 0
	}
	var n int
	_, _ = fmt.Sscanf(v, "%d", &n)
	return n
}

// SharedRealm reports whether the customer realm is also an operator realm (admin or admin API).
func (c *Config) SharedRealm() bool {
	main := strings.TrimRight(c.Auth.Main.IssuerURI, "/")
	if main == "" {
		return false
	}
	return main == strings.TrimRight(c.Auth.Admin.IssuerURI, "/") || main == strings.TrimRight(c.Auth.AdminAPI.IssuerURI, "/")
}

// updateCheckMode never fails the start: whoever writes something unexpected here most likely wants no request.
func updateCheckMode(value, doNotTrack string) string {
	switch strings.ToLower(strings.TrimSpace(doNotTrack)) {
	case "", "0", "false":
	default:
		return "off"
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "on", "true", "1", "yes":
		return "on"
	case "log":
		return "log"
	}
	return "off"
}

func boolEnv(key string) bool {
	return strings.EqualFold(os.Getenv(key), "true")
}

func intOr(v, fallback int) int {
	if v == 0 {
		return fallback
	}
	return v
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
