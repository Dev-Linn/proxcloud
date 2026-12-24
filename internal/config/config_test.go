package config

import (
	"strings"
	"testing"
)

func TestDurableJobsNoRabbitDefaultAndMigrationGuard(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_DB_URL", "postgres://primary/db")
	t.Setenv("PROXCLOUD_DB_READ_URL", "postgres://history/db")
	t.Setenv("PROXCLOUD_RABBITMQ_HOST", "")
	t.Setenv("PROXCLOUD_JOBS_RABBIT_FANOUT", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.DB.URL == c.DB.ReadURL || c.Jobs.WorkerConcurrency != 2 {
		t.Fatalf("wrong primary/stats defaults: %+v", c)
	}
	c.Jobs.RabbitFanout = true
	if err = c.Validate(); err == nil || !strings.Contains(err.Error(), "drain/reconcile") {
		t.Fatalf("legacy lost-jobs migration not guarded: %v", err)
	}
}

func TestReminderOutboxOptInRequiresStrictKeyButNeverDispatch(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_DB_URL", "postgres://primary/db")
	t.Setenv("PROXCLOUD_JOBS_RABBIT_FANOUT", "")
	t.Setenv("PROXCLOUD_ENCRYPTION_DEFAULT_KEY", "legacy-short")
	t.Setenv("PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED", "")
	c, err := Load()
	if err != nil || c.Mail.ReminderOutboxEnabled || c.Validate() != nil {
		t.Fatal("legacy default changed")
	}
	t.Setenv("PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED", "true")
	c, err = Load()
	if err != nil || c.Validate() == nil {
		t.Fatal("short key accepted for durable reminders")
	}
	t.Setenv("PROXCLOUD_ENCRYPTION_DEFAULT_KEY", strings.Repeat("fixture-only-", 3))
	c, err = Load()
	if err != nil || !c.Mail.ReminderOutboxEnabled || c.Validate() != nil {
		t.Fatalf("durable enqueue configuration rejected: %v", err)
	}
	t.Setenv("PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED", "private-invalid-canary")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "canary") {
		t.Fatal("malformed opt-in accepted or echoed")
	}
}

func TestDurableJobBounds(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_DB_URL", "postgres://primary/db")
	t.Setenv("PROXCLOUD_JOBS_RABBIT_FANOUT", "")
	for _, value := range []string{"0", "-1", "17"} {
		t.Setenv("PROXCLOUD_JOBS_WORKER_CONCURRENCY", value)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.Validate() == nil {
			t.Fatalf("unbounded worker concurrency %s", value)
		}
	}
	t.Setenv("PROXCLOUD_JOBS_WORKER_CONCURRENCY", "garbage-canary-do-not-echo")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "garbage-canary") {
		t.Fatalf("malformed concurrency not safely rejected: %v", err)
	}
	t.Setenv("PROXCLOUD_JOBS_WORKER_CONCURRENCY", "2")
	t.Setenv("PROXCLOUD_JOBS_POLL_INTERVAL", "nonsense")
	if _, err := Load(); err == nil {
		t.Fatal("invalid duration ignored")
	}
}

// A self-signed gateway certificate: its CA is the certificate unless one is named, and it needs the URL (its host is
// the certificate's) and the two file paths.
func TestCSIGatewaySelfSigned(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_DB_URL", "postgres://primary/db")
	t.Setenv("PROXCLOUD_JOBS_RABBIT_FANOUT", "")
	t.Setenv("PROXCLOUD_CSI_GATEWAY_ADDR", ":8444")
	t.Setenv("PROXCLOUD_CSI_GATEWAY_TLS_CERT", "/var/lib/proxcloud/gateway/tls.crt")
	t.Setenv("PROXCLOUD_CSI_GATEWAY_TLS_KEY", "/var/lib/proxcloud/gateway/tls.key")
	t.Setenv("PROXCLOUD_CSI_GATEWAY_URL", "https://192.0.2.7:8444")
	t.Setenv("PROXCLOUD_CSI_GATEWAY_CA_FILE", "")
	t.Setenv("PROXCLOUD_CSI_GATEWAY_SELF_SIGNED", "true")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil || !c.CSIGateway.SelfSigned || c.CSIGateway.CAFile != "/var/lib/proxcloud/gateway/tls.crt" {
		t.Fatalf("%v %+v", err, c.CSIGateway)
	}
	c.CSIGateway.URL = ""
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "PROXCLOUD_CSI_GATEWAY_SELF_SIGNED") {
		t.Fatalf("self-signed without a URL: %v", err)
	}
	t.Setenv("PROXCLOUD_CSI_GATEWAY_SELF_SIGNED", "")
	if c, _ := Load(); c.CSIGateway.SelfSigned || c.CSIGateway.CAFile != "" {
		t.Fatalf("off by default: %+v", c.CSIGateway)
	}
}

func TestTemplateUpdatesCatalogModes(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG", "")
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Jobs.TemplateUpdatesCatalogMode != "follow" || c.Jobs.TemplateUpdatesCatalogDigest != "" {
		t.Fatalf("default: %q %q", c.Jobs.TemplateUpdatesCatalogMode, c.Jobs.TemplateUpdatesCatalogDigest)
	}
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG", "pinned")
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST", "sha256:"+strings.Repeat("a", 64))
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Jobs.TemplateUpdatesCatalogMode != "pinned" || !strings.HasPrefix(c.Jobs.TemplateUpdatesCatalogDigest, "sha256:") {
		t.Fatalf("pinned: %q %q", c.Jobs.TemplateUpdatesCatalogMode, c.Jobs.TemplateUpdatesCatalogDigest)
	}
}

func TestTemplateUpdatesCatalogRegistry(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Jobs.TemplateUpdatesCatalogRegistry != "" {
		t.Fatalf("default: %q", c.Jobs.TemplateUpdatesCatalogRegistry)
	}
	t.Setenv("PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY", "mirror.internal:5000")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Jobs.TemplateUpdatesCatalogRegistry != "mirror.internal:5000" {
		t.Fatalf("registry: %q", c.Jobs.TemplateUpdatesCatalogRegistry)
	}
	// The value cmd/api hands to templateupdates.NewCatalogReader is exactly
	// this one field (main.go: CatalogConfig{Registry: cfg.Jobs...}). The
	// wiring itself — the constructor validating and carrying it — cannot be
	// exercised from here: templateupdates imports this package, so the
	// dependency runs the other way (it is covered by
	// TestNewCatalogReaderMirror in internal/templateupdates).
}

func TestUpdateCheckFromTheEnvironment(t *testing.T) {
	t.Setenv("PROXCLOUD_CONFIG_FILE", t.TempDir()+"/absent")
	for _, c := range []struct{ value, doNotTrack, method, mode, wantMethod string }{
		{"", "", "", "on", "unknown"},
		{"on", "", "helm", "on", "helm"},
		{"TRUE", "0", "compose", "on", "compose"},
		{"1", "false", "Helm", "on", "unknown"},
		{"yes", "", "site-7", "on", "unknown"},
		{"Log", "", "", "log", "unknown"},
		{"off", "", "", "off", "unknown"},
		{"false", "", "", "off", "unknown"},
		{"0", "", "", "off", "unknown"},
		{"disabled", "", "", "off", "unknown"}, // not known: off
		{"on", "1", "helm", "off", "helm"},     // DO_NOT_TRACK wins
		{"log", "true", "", "off", "unknown"},
		{"", "yes", "", "off", "unknown"},
	} {
		t.Setenv("PROXCLOUD_UPDATE_CHECK", c.value)
		t.Setenv("DO_NOT_TRACK", c.doNotTrack)
		t.Setenv("PROXCLOUD_INSTALL_METHOD", c.method)
		got, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if got.UpdateCheck.Mode != c.mode || got.UpdateCheck.Method != c.wantMethod {
			t.Errorf("%+v: got %+v", c, got.UpdateCheck)
		}
	}
}

// The maintenance jobs run unless somebody says no in so many words; a word the switch does not know stops the start.
func TestMaintenanceSwitch(t *testing.T) {
	t.Setenv("PROXCLOUD_JOBS_RABBIT_FANOUT", "")
	for v, off := range map[string]bool{"": false, "true": false, "false": true, "False": true} {
		t.Setenv("PROXCLOUD_JOBS_MAINTENANCE_ENABLED", v)
		if c, err := Load(); err != nil || c.Jobs.MaintenanceOff != off || c.Jobs.SchedulerEnabled {
			t.Errorf("%q: %v", v, err)
		}
	}
	t.Setenv("PROXCLOUD_JOBS_MAINTENANCE_ENABLED", "no")
	if _, err := Load(); err == nil {
		t.Error("a word that is neither true nor false was taken")
	}
}
