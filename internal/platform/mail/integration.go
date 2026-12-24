package mail

import (
	"context"
	netmail "net/mail"
	"strconv"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// integration.go builds a Mailer from the admin-configured "SMTP" thirdPartyIntegration (Admin →
// Integrations → Mail). This is the DB mail gateway an operator sets up in the UI; it takes
// precedence over the PROXCLOUD_MAIL_* env gateway (which stays as the bootstrap/fallback).

// smtpIntegration decodes the "SMTP" thirdPartyIntegration doc. Field keys match the admin
// integrations page SMTP schema (web/admin IntegrationsPage): config.{domain,port,username,
// fromName,fromEmail,noAuth} + secret.password. The password is stored ENCRYPTED at rest (admin
// write path → esSvc.EncryptSecret) and decrypted here with the passed encryptor; textcrypt is
// fail-open, so a nil encryptor or a legacy plaintext value passes through unchanged.
type smtpIntegration struct {
	Config struct {
		Domain    string `json:"domain"`
		Port      any    `json:"port"`
		Username  string `json:"username"`
		FromName  string `json:"fromName"`
		FromEmail string `json:"fromEmail"`
		NoAuth    bool   `json:"noAuth"`
	} `json:"config"`
	Secret struct {
		Password string `json:"password"`
	} `json:"secret"`
}

// SMTPFromStore builds an SMTP Mailer from the "SMTP" thirdPartyIntegration in the given store.
// Returns ok=false when no SMTP integration is configured, or it lacks host/from — the caller then
// falls back to the PROXCLOUD_MAIL_* env gateway (FromEnv). enc is an OPTIONAL, nil-safe encryptor
// (variadic so existing 2-arg callers/tests compile unchanged) used to decrypt secret.password;
// textcrypt fail-open means a nil enc or a legacy plaintext value passes through untouched.
func SMTPFromStore(ctx context.Context, store *pgdoc.Store, enc ...*textcrypt.Encryptor) (Mailer, string, bool) {
	cfg, name, ok, err := integrationConfig(ctx, store, enc...)
	if err != nil || !ok {
		return nil, "", false
	}
	from := cfg.From
	if name != "" {
		from = name + " <" + cfg.From + ">"
	}
	return NewSMTPMailer(cfg), from, true
}

// Gateway returns the settings the portal's own mail is sent with, resolved like each send does: the SMTP
// integration, else the PROXCLOUD_MAIL_* environment. cfg.From is the bare address, fromName its display name.
// ok=false without an error means there is no mail server; an error means it is not known.
func Gateway(ctx context.Context, store *pgdoc.Store, enc *textcrypt.Encryptor) (cfg Config, fromName string, ok bool, err error) {
	if cfg, fromName, ok, err = integrationConfig(ctx, store, enc); ok || err != nil {
		return cfg, fromName, ok, err
	}
	if cfg = envConfig(); !cfg.Enabled() {
		return Config{}, "", false, nil
	}
	if a, err := netmail.ParseAddress(cfg.From); err == nil {
		cfg.From, fromName = a.Address, a.Name
	}
	return cfg, fromName, true, nil
}

// integrationConfig reads the SMTP integration. ok=false: there is none, or it lacks host or from.
func integrationConfig(ctx context.Context, store *pgdoc.Store, enc ...*textcrypt.Encryptor) (Config, string, bool, error) {
	if store == nil {
		return Config{}, "", false, nil
	}
	var doc smtpIntegration
	ok, err := store.FindOne(ctx, pgdoc.M{"thirdParty": "SMTP"}, &doc)
	if err != nil || !ok {
		return Config{}, "", false, err
	}
	if len(enc) > 0 && enc[0] != nil {
		doc.Secret.Password = enc[0].Decrypt(doc.Secret.Password)
	}
	c := doc.Config
	if c.Domain == "" || c.FromEmail == "" { // mirror Config.Enabled(): need host + from
		return Config{}, "", false, nil
	}
	cfg := Config{
		Host:     c.Domain,
		Port:     portToStr(c.Port),
		Username: c.Username,
		Password: doc.Secret.Password,
		From:     c.FromEmail,
	}
	if c.NoAuth {
		cfg.Username, cfg.Password = "", ""
	}
	return cfg, c.FromName, true, nil
}

// portToStr renders the JSON-decoded port (JSON yields float64/int32/int64/string) as a
// string, defaulting to 587 when absent or zero.
func portToStr(v any) string {
	switch n := v.(type) {
	case string:
		if n != "" {
			return n
		}
	case float64:
		if n != 0 {
			return strconv.FormatInt(int64(n), 10)
		}
	case int32:
		if n != 0 {
			return strconv.FormatInt(int64(n), 10)
		}
	case int64:
		if n != 0 {
			return strconv.FormatInt(n, 10)
		}
	case int:
		if n != 0 {
			return strconv.Itoa(n)
		}
	}
	return "587"
}
